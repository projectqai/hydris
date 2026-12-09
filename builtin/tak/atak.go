package view

import (
	"context"
	"fmt"
	"log/slog"
	"net"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/hal"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// ATAK on the same device.
//
// ATAK's own inputs (8087, 4242) only take CoT in; nothing comes back on
// them. As a client of a TAK server, though, ATAK streams both ways: its
// position, markers and chat go up, the server's picture comes down. So hydris
// runs a loopback tcp_server for it, and "Connect ATAK" hands ATAK a
// connection to it as an imported preference file, exactly as a user would
// share one. ATAK adds the connection to the ones it has and keeps it.
//
// The import brings ATAK to the front, and importing again asks the user
// whether to overwrite it, so it happens only when the user asks.
//
// The server exists as soon as ATAK is found, and "Connect ATAK" is an action
// of it rather than of tak.service: the UI shows actions only in an entity's
// Config tab, which tak.service, having no schema, lacks.

const (
	atakServerID   = "tak.atak"
	atakTaskableID = "tak.atak.connect"
	// Not 8088, the default of a tcp_server the user adds: on Linux, and so
	// on Android, a listener on :8088 and one on 127.0.0.1:8088 exclude each
	// other, whichever binds second fails. ATAK learns the port from the
	// import, so nobody needs to know it.
	atakListen = "127.0.0.1:18088"
	// ATAK keys an import by its file name: a fixed name replaces our
	// connection on a second import instead of adding another.
	atakPrefFile = "hydris.pref"
)

// runATAK offers "Connect ATAK" when the platform can reach an installed ATAK.
func runATAK(ctx context.Context, logger *slog.Logger, serviceID string) {
	if hal.P.TAKApp == nil || hal.P.TAKImport == nil {
		return
	}
	pkg := hal.P.TAKApp()
	if pkg == "" {
		return
	}
	logger.Info("ATAK installed", "package", pkg)

	grpcConn, err := builtin.BuiltinClientConn("tak")
	if err != nil {
		logger.Error("ATAK: grpc connect", "error", err)
		return
	}
	defer func() { _ = grpcConn.Close() }()
	client := pb.NewWorldServiceClient(grpcConn)

	if err := ensureATAKServer(ctx, client, serviceID); err != nil {
		logger.Error("ATAK: create server", "error", err)
		return
	}

	controllerName := "tak"
	if _, err := client.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{{
		Id:         atakTaskableID,
		Controller: &pb.Controller{Id: &controllerName},
		Taskable: &pb.TaskableComponent{
			Label:    proto.String("Connect ATAK"),
			Icon:     proto.String("radio"),
			Mode:     pb.TaskableMode_TaskableModeReconcile,
			Effect:   proto.String("Add hydris as a server in ATAK on this device, so both share their picture. Opens ATAK to import the connection."),
			Assignee: []*pb.TaskableAssignee{{EntityId: proto.String(atakServerID)}},
		},
	}}}); err != nil {
		logger.Error("ATAK: push taskable", "error", err)
		return
	}

	id := atakTaskableID
	stream, err := goclient.WatchEntitiesWithRetry(ctx, client, &pb.ListEntitiesRequest{
		Filter: &pb.EntityFilter{
			Id:        &id,
			Component: []uint32{uint32(pb.EntityComponent_EntityComponentTaskExecution)},
		},
	})
	if err != nil {
		logger.Error("ATAK: watch taskable", "error", err)
		return
	}

	for {
		event, err := stream.Recv()
		if err != nil {
			return
		}
		if event.Entity == nil || event.T != pb.EntityChange_EntityChangeUpdated {
			continue
		}
		exec := event.Entity.TaskExecution
		if exec == nil || exec.State != pb.TaskExecutionState_TaskExecutionStatePending {
			continue
		}

		if err := connectATAK(ctx, client, serviceID); err != nil {
			logger.Error("Connect ATAK failed", "error", err)
			pushATAKExec(ctx, client, pb.TaskExecutionState_TaskExecutionStateFailed, err.Error())
			continue
		}
		logger.Info("Handed hydris connection to ATAK", "package", pkg)
		pushATAKExec(ctx, client, pb.TaskExecutionState_TaskExecutionStateCompleted, "")
	}
}

// ensureATAKServer creates the loopback server ATAK connects to. A server the
// user may have changed is left alone. Anything less is completed, keeping
// its config: a controller stopped by a hard reset can push its last state
// after the world was cleared, leaving an entity with that state only.
func ensureATAKServer(ctx context.Context, client pb.WorldServiceClient, serviceID string) error {
	var cfgValue *structpb.Struct
	if existing, _ := client.GetEntity(ctx, &pb.GetEntityRequest{Id: atakServerID}); existing != nil && existing.Entity != nil {
		e := existing.Entity
		if e.GetDevice().GetClass() == "tcp_server" && e.GetConfig().GetValue() != nil {
			return nil
		}
		cfgValue = e.GetConfig().GetValue()
	}
	controllerName := "tak"
	cfg := cfgValue
	if cfg == nil {
		// ATAK on this device knows where the device is
		cfg, _ = structpb.NewStruct(map[string]any{"listen": atakListen, "self_position": true})
	}
	_, err := client.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{{
		Id:         atakServerID,
		Label:      proto.String("ATAK"),
		Controller: &pb.Controller{Id: &controllerName},
		Device: &pb.DeviceComponent{
			Parent:   &serviceID,
			Class:    proto.String("tcp_server"),
			Category: proto.String("Network"),
		},
		Config: &pb.ConfigurationComponent{Value: cfg},
	}}})
	return err
}

// connectATAK hands ATAK the connection to its loopback server.
func connectATAK(ctx context.Context, client pb.WorldServiceClient, serviceID string) error {
	if err := ensureATAKServer(ctx, client, serviceID); err != nil {
		return fmt.Errorf("create server: %w", err)
	}
	listen := atakListen
	if existing, _ := client.GetEntity(ctx, &pb.GetEntityRequest{Id: atakServerID}); existing != nil && existing.Entity != nil {
		listen = configString(existing.Entity, "listen", atakListen)
	}

	address, err := atakConnectAddress(listen)
	if err != nil {
		return err
	}
	return hal.P.TAKImport(atakPrefFile, atakPref(address))
}

// atakConnectAddress turns a listen address into the one ATAK, on this
// device, dials.
func atakConnectAddress(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("listen address %q: %w", listen, err)
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, port), nil
}

// atakPref is an ATAK preference file adding one streaming connection.
func atakPref(address string) []byte {
	return []byte(`<?xml version='1.0' standalone='yes'?>
<preferences>
  <preference version="1" name="cot_streams">
    <entry key="count" class="class java.lang.Integer">1</entry>
    <entry key="description0" class="class java.lang.String">hydris</entry>
    <entry key="enabled0" class="class java.lang.Boolean">true</entry>
    <entry key="connectString0" class="class java.lang.String">` + address + `:tcp</entry>
  </preference>
</preferences>
`)
}

func pushATAKExec(ctx context.Context, client pb.WorldServiceClient, state pb.TaskExecutionState, reason string) {
	exec := &pb.TaskExecutionComponent{Task: atakTaskableID, State: state}
	if reason != "" {
		exec.Reason = &reason
	}
	_, _ = client.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{{
		Id:            atakTaskableID,
		TaskExecution: exec,
	}}})
}
