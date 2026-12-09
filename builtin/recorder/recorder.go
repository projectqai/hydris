// Package recorder is the recorder.service entity: the operator's handle on
// the history recorder (engine/history). Its config sets the storage limit,
// whether what is not media is compressed and whether every span is
// recorded; its taskables clear the recording and stop or resume it. The engine hands the recorder over with Attach
// before the builtins start.
package recorder

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/builtin/controller"
	"github.com/projectqai/hydris/engine/history"
	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/pkg/tracing"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	controllerName = "recorder"
	// ServiceEntity is the recorder's service entity, carrying its config.
	ServiceEntity = "recorder.service"
	// TaskClear deletes the recorded history (as HistoryService.Clear).
	TaskClear = "recorder.clear"
	// TaskStop stops recording; TaskResume starts it again. One of the two
	// is present at a time, saying what can be done now.
	TaskStop   = "recorder.stop"
	TaskResume = "recorder.resume"

	// keys of the config
	keyTraces   = "traces"
	keyLimit    = "limit"
	keyStreams  = "streams"
	keyCompress = "compress"
)

var (
	mu       sync.Mutex
	rec      *history.Recorder
	attached = make(chan struct{})
	once     sync.Once
)

// Attach hands the engine's recorder to the service; nil says recording is
// disabled on this node. Called once, before the builtins start.
func Attach(r *history.Recorder) {
	mu.Lock()
	rec = r
	mu.Unlock()
	once.Do(func() { close(attached) })
}

func recorder() *history.Recorder {
	mu.Lock()
	defer mu.Unlock()
	return rec
}

func init() {
	builtin.Register(controllerName, Run)
}

func schema() *structpb.Struct {
	s, _ := structpb.NewStruct(map[string]any{
		"type": "object",
		"properties": map[string]any{
			keyTraces: map[string]any{
				"type":        "boolean",
				"title":       "Record all traces",
				"description": "Keep every OpenTelemetry span of this node in the recording (otel/traces), routine reads and housekeeping included. Logs are always recorded.",
				"default":     false,
			},
			keyStreams: map[string]any{
				"type":        "boolean",
				"title":       "Record all streams",
				"description": "Record every stream of every entity, video included, all the time. Off: a stream is recorded while it is produced anyway, e.g. while someone watches a camera or a detector analyzes it. On, cameras and other producers run all the time.",
				"default":     false,
			},
			keyCompress: map[string]any{
				"type":        "boolean",
				"title":       "Compress",
				"description": "Compress what is recorded that is not video or images (the world, logs, traces, other stream data) as it is written, with zstd. Video and images are compressed already and recorded as they come. Applies from the next recording file on, within a minute.",
				"default":     true,
			},
			keyLimit: map[string]any{
				"type":        "string",
				"title":       "Storage limit",
				"description": "How much disk the recording may use, video included: a size (100GB, 512MiB) or a share of the disk (80%). The oldest recording files are deleted when over it, and a tenth of the disk always stays free. Empty: the node's --history-limit (100GB).",
				"default":     "",
			},
		},
	})
	return s
}

func serviceEntity() *pb.Entity {
	return &pb.Entity{
		Id:    ServiceEntity,
		Label: proto.String("Recorder"),
		Controller: &pb.Controller{
			Id: proto.String(controllerName),
		},
		Device: &pb.DeviceComponent{
			Category: proto.String("System"),
			State:    pb.DeviceState_DeviceStateActive,
		},
		Configurable: &pb.ConfigurableComponent{
			Schema: schema(),
		},
		Interactivity: &pb.InteractivityComponent{
			Icon: proto.String("disc"),
		},
	}
}

func taskable(id, label, icon, effect string) *pb.Entity {
	return &pb.Entity{
		Id:         id,
		Controller: &pb.Controller{Id: proto.String(controllerName)},
		Taskable: &pb.TaskableComponent{
			Label:    proto.String(label),
			Icon:     proto.String(icon),
			Mode:     pb.TaskableMode_TaskableModeReconcile,
			Effect:   proto.String(effect),
			Assignee: []*pb.TaskableAssignee{{EntityId: proto.String(ServiceEntity)}},
		},
	}
}

type config struct {
	traces   bool
	limit    string
	streams  bool
	compress bool
}

func configFrom(e *pb.Entity) config {
	var c config
	f := e.GetConfig().GetValue().GetFields()
	if v, ok := f[keyTraces]; ok {
		c.traces = v.GetBoolValue()
	}
	if v, ok := f[keyLimit]; ok {
		c.limit = v.GetStringValue()
	}
	c.streams = f[keyStreams].GetBoolValue()
	c.compress = true // the default, unless said otherwise
	if v, ok := f[keyCompress]; ok {
		c.compress = v.GetBoolValue()
	}
	return c
}

// Run publishes recorder.service and its taskables and applies the config.
func Run(ctx context.Context, logger *slog.Logger, _ string) error {
	if err := controller.Push(ctx, controllerName, serviceEntity()); err != nil {
		return fmt.Errorf("push service entity: %w", err)
	}
	select {
	case <-attached:
	case <-ctx.Done():
		return ctx.Err()
	}
	r := recorder()
	if r == nil {
		return controller.Run(ctx, controllerName, ServiceEntity, func(context.Context, *pb.Entity, func()) error {
			return fmt.Errorf("%w: history recording is disabled on this node (--history-limit 0)", controller.ErrConflict)
		})
	}

	// its state is published as metrics on ServiceEntity by the engine
	go runTasks(ctx, logger, r)

	return controller.Run(ctx, controllerName, ServiceEntity, func(ctx context.Context, entity *pb.Entity, ready func()) error {
		c := configFrom(entity)
		if err := r.SetLimit(c.limit); err != nil {
			return fmt.Errorf("%w: %v", controller.ErrConflict, err)
		}
		r.SetCompression(c.compress)
		tracing.SetRecordAll(c.traces)
		logger.Info("recorder configured", "traces", c.traces, "limit", c.limit, "streams", c.streams, "compress", c.compress)
		ready()
		if c.streams {
			return readAllStreams(ctx, logger)
		}
		<-ctx.Done()
		return nil
	})
}

// runTasks publishes the taskables and runs their executions: clear, and
// stop or resume, whichever applies.
func runTasks(ctx context.Context, logger *slog.Logger, r *history.Recorder) {
	grpcConn, err := builtin.BuiltinClientConn(controllerName)
	if err != nil {
		logger.Error("recorder: connect", "error", err)
		return
	}
	defer func() { _ = grpcConn.Close() }()
	client := pb.NewWorldServiceClient(grpcConn)

	push := func(es ...*pb.Entity) {
		if _, err := client.Push(ctx, &pb.EntityChangeRequest{Changes: es}); err != nil && ctx.Err() == nil {
			logger.Warn("recorder: push", "error", err)
		}
	}
	expire := func(id string) {
		if _, err := client.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: id}); err != nil && ctx.Err() == nil {
			logger.Warn("recorder: expire", "id", id, "error", err)
		}
	}
	// the one of stop and resume that applies now
	publishState := func() {
		if r.Paused() {
			expire(TaskStop)
			push(taskable(TaskResume, "Resume recording", "circle-play", "Start recording the world, logs, traces and streams again, from a keyframe"))
		} else {
			expire(TaskResume)
			push(taskable(TaskStop, "Stop recording", "circle-stop", "Stop recording the world, logs and traces until resumed; what was recorded stays"))
		}
	}
	push(taskable(TaskClear, "Clear history", "trash-2", "Delete the recorded history of this node; recording continues"))
	publishState()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, id := range []string{TaskClear, TaskStop, TaskResume} {
			_, _ = client.ExpireEntity(ctx, &pb.ExpireEntityRequest{Id: id})
		}
	}()

	stream, err := goclient.WatchEntitiesWithRetry(ctx, client, &pb.ListEntitiesRequest{
		Filter: &pb.EntityFilter{
			Component: []uint32{uint32(pb.EntityComponent_EntityComponentTaskExecution)},
			Or: []*pb.EntityFilter{
				{Id: proto.String(TaskClear)}, {Id: proto.String(TaskStop)}, {Id: proto.String(TaskResume)},
			},
		},
	})
	if err != nil {
		logger.Error("recorder: watch executions", "error", err)
		return
	}
	for {
		event, err := stream.Recv()
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("recorder: execution watch lost", "error", err)
			}
			return
		}
		e := event.GetEntity()
		exec := e.GetTaskExecution()
		if event.T != pb.EntityChange_EntityChangeUpdated || exec == nil || exec.State != pb.TaskExecutionState_TaskExecutionStatePending {
			continue
		}
		var runErr error
		switch e.Id {
		case TaskClear:
			logger.Warn("recorder: clearing the history")
			r.Clear()
		case TaskStop:
			r.SetPaused(true)
		case TaskResume:
			r.SetPaused(false)
		default:
			runErr = errors.New("unknown task")
		}
		done := &pb.TaskExecutionComponent{Task: e.Id, State: pb.TaskExecutionState_TaskExecutionStateCompleted}
		if runErr != nil {
			done.State, done.Reason = pb.TaskExecutionState_TaskExecutionStateFailed, proto.String(runErr.Error())
		}
		push(&pb.Entity{Id: e.Id, TaskExecution: done})
		if e.Id == TaskStop || e.Id == TaskResume {
			publishState()
		}
	}
}
