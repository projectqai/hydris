package federation

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/projectqai/hydris/builtin/controller"
	"github.com/projectqai/hydris/goclient"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// asCreds makes calls as a declared actor, as builtins do (the test
// servers treat every connection as in-process).
type asCreds struct{ name, actor, node string }

func (c asCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	md := map[string]string{"x-builtin-name": c.name, "x-builtin-actor": c.actor}
	if c.node != "" {
		md["x-federation-node"] = c.node
	}
	return md, nil
}
func (asCreds) RequireTransportSecurity() bool { return false }

func dialAs(t *testing.T, n *testNode, c asCreds) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient(n.addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(c))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// startLink runs a link on node local, pulling from remote. It is the
// actor id on local and "<local node>.link" on the remote.
func startLink(t *testing.T, id string, local, remote *testNode) *flows {
	t.Helper()
	remoteSelf := local.nodeID + ".link"
	lc := dialAs(t, local, asCreds{name: "federation", actor: id, node: remote.nodeID})
	rc := dialAs(t, remote, asCreds{name: "federation", actor: remoteSelf})
	i := &Instance{entityID: id, logger: slog.Default()}
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan *flows, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = i.linkWith(ctx, lc, rc, id, remoteSelf, remote.nodeID, func(f *flows) { got <- f })
	}()
	t.Cleanup(func() { cancel(); <-done })
	return <-got
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// producer writes image samples of an entity on a node while it has
// readers, as a camera driver does.
type producer struct {
	producing atomic.Bool
	mu        sync.Mutex
	written   map[int64]bool // freshes
}

func startProducer(t *testing.T, n *testNode, id string) *producer {
	t.Helper()
	conn := dialAs(t, n, asCreds{name: "camera", actor: "camera"})
	world := pb.NewWorldServiceClient(conn)
	streams := pb.NewStreamServiceClient(conn)
	p := &producer{written: map[int64]bool{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			time.Sleep(20 * time.Millisecond)
			resp, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: id})
			if err != nil {
				continue
			}
			wanted := len(goclient.StreamReaders(resp.Entity.GetStream(), pb.EntityComponent_EntityComponentImage)) > 0
			p.producing.Store(wanted)
			if !wanted {
				continue
			}
			fresh := time.Now()
			p.mu.Lock()
			p.written[fresh.UnixNano()] = true
			p.mu.Unlock()
			_, _ = streams.Write(ctx, &pb.StreamWriteRequest{Values: []*pb.Entity{{
				Id:       id,
				Lifetime: &pb.Lifetime{Fresh: timestamppb.New(fresh)},
				Image:    &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "image/jpeg"}}, Data: []byte("jpeg")},
			}}})
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return p
}

func (p *producer) wrote(fresh int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.written[fresh]
}

func camera(id, node string) *pb.Entity {
	return &pb.Entity{
		Id:         id,
		Routing:    &pb.Routing{Channels: []*pb.Channel{{}}},
		Controller: &pb.Controller{Node: proto.String(node)},
		Camera:     &pb.CameraComponent{},
	}
}

// readImages reads the images of an entity on a node as "viewer", and
// hands each fresh to got, until the returned cancel is called.
func readImages(t *testing.T, n *testNode, id string, got func(int64)) context.CancelFunc {
	t.Helper()
	conn := dialAs(t, n, asCreds{name: "viewer", actor: "viewer"})
	ctx, cancel := context.WithCancel(context.Background())
	r, err := pb.NewStreamServiceClient(conn).OpenRead(ctx, &pb.OpenStream{
		Read: []*pb.StreamScope{{EntityId: id, Component: pb.EntityComponent_EntityComponentImage}},
	})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			resp, err := r.Recv()
			if err != nil {
				return
			}
			for _, v := range resp.GetValues().GetValues() {
				got(v.GetLifetime().GetFresh().AsTime().UnixNano())
			}
		}
	}()
	return cancel
}

func shortLinger(nodes ...*testNode) {
	for _, n := range nodes {
		n.engine.SetStreamLinger(100 * time.Millisecond)
	}
}

// A reader downstream makes the producer upstream produce; its samples
// arrive downstream with the fresh they were written with. When the reader
// goes, the link closes its session and the producer stops.
func TestFlows_ReaderDownstreamPullsSamples(t *testing.T) {
	up, down := startTestNode(t), startTestNode(t)
	shortLinger(up, down)
	up.push(t, camera("cam1", up.nodeID))
	p := startProducer(t, up, "cam1")
	f := startLink(t, "link.down", down, up)
	eventually(t, "the camera downstream", func() bool { return down.has(t, "cam1") })

	time.Sleep(100 * time.Millisecond)
	if p.producing.Load() {
		t.Fatal("producing without a reader")
	}

	var mu sync.Mutex
	var got []int64
	stop := readImages(t, down, "cam1", func(fresh int64) { mu.Lock(); got = append(got, fresh); mu.Unlock() })
	eventually(t, "samples downstream", func() bool { mu.Lock(); defer mu.Unlock(); return len(got) >= 5 })
	mu.Lock()
	for _, fresh := range got {
		if !p.wrote(fresh) {
			t.Errorf("sample %d arrived with a fresh the producer did not write", fresh)
		}
	}
	mu.Unlock()
	if f.isRunning(flowKey{"cam1", pb.EntityComponent_EntityComponentImage, true}) {
		t.Error("a flow downstream → upstream without a reader upstream")
	}

	stop()
	key := flowKey{"cam1", pb.EntityComponent_EntityComponentImage, false}
	eventually(t, "the link to close its session", func() bool { return !f.isRunning(key) })
	eventually(t, "the producer to stop", func() bool { return !p.producing.Load() })
}

// Manual control from an operator downstream reaches the vehicle's
// controller upstream, which reads it through a session.
func TestFlows_ManualControlReachesVehicle(t *testing.T) {
	up, down := startTestNode(t), startTestNode(t)
	shortLinger(up, down)
	up.push(t, &pb.Entity{
		Id:            "veh",
		Routing:       &pb.Routing{Channels: []*pb.Channel{{}}},
		Controller:    &pb.Controller{Node: proto.String(up.nodeID)},
		ManualControl: &pb.ManualControlComponent{},
	})
	startLink(t, "link.down", down, up)
	eventually(t, "the vehicle downstream", func() bool { return down.has(t, "veh") })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	vehicle := dialAs(t, up, asCreds{name: "vehicle", actor: "vehicle"})
	frames := make(chan float32, 64)
	controller.WatchManualControl(ctx, slog.Default(), vehicle, "veh", func(a *pb.ManualControlAxes) {
		if a != nil {
			select {
			case frames <- a.GetForward():
			default:
			}
		}
	})

	operator := pb.NewWorldServiceClient(dialAs(t, down, asCreds{name: "operator", actor: "operator"}))
	session := "op1"
	deadline := time.After(10 * time.Second)
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case fwd := <-frames:
			if fwd != 0.5 {
				t.Fatalf("forward = %v", fwd)
			}
			if e := up.get(t, "veh"); e.GetTargetManualControl() != nil {
				t.Error("a manual control frame reached head")
			}
			return
		case <-tick.C:
			fwd := float32(0.5)
			_, _ = operator.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{{
				Id: "veh",
				TargetManualControl: &pb.TargetManualControlComponent{
					Session: &session,
					Input:   []*pb.ManualControlInput{{Axes: &pb.ManualControlAxes{Forward: &fwd}}},
				},
			}}})
		case <-deadline:
			t.Fatal("no frame reached the vehicle")
		}
	}
}

// Hub topology A ← H ← B: a reader on B makes A produce, through H. Each
// sample reaches B once, no flow runs back towards A, and when the reader
// goes every flow ends and A stops.
func TestFlows_HubNoLoop(t *testing.T) {
	a, h, b := startTestNode(t), startTestNode(t), startTestNode(t)
	shortLinger(a, h, b)
	a.push(t, camera("cam1", a.nodeID))
	p := startProducer(t, a, "cam1")
	l1 := startLink(t, "link.h", h, a)
	l2 := startLink(t, "link.b", b, h)
	eventually(t, "the camera on B", func() bool { return b.has(t, "cam1") })

	var mu sync.Mutex
	seen := map[int64]int{}
	stop := readImages(t, b, "cam1", func(fresh int64) { mu.Lock(); seen[fresh]++; mu.Unlock() })
	eventually(t, "samples on B", func() bool { mu.Lock(); defer mu.Unlock(); return len(seen) >= 10 })

	up := func(f *flows) bool {
		return f.isRunning(flowKey{"cam1", pb.EntityComponent_EntityComponentImage, true})
	}
	if up(l1) || up(l2) {
		t.Error("a flow back towards the producer")
	}
	mu.Lock()
	for fresh, n := range seen {
		if n != 1 || !p.wrote(fresh) {
			t.Errorf("sample %d arrived %d times (written by A: %v)", fresh, n, p.wrote(fresh))
		}
	}
	mu.Unlock()

	stop()
	down := flowKey{"cam1", pb.EntityComponent_EntityComponentImage, false}
	eventually(t, "every flow to end", func() bool { return !l1.isRunning(down) && !l2.isRunning(down) })
	eventually(t, "A to stop", func() bool { return !p.producing.Load() })
}
