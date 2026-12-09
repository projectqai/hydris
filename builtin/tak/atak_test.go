package view

import (
	"context"
	"net"
	"strings"
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestATAKConnectAddress(t *testing.T) {
	for listen, want := range map[string]string{
		"127.0.0.1:8088": "127.0.0.1:8088",
		":8088":          "127.0.0.1:8088",
		"0.0.0.0:9000":   "127.0.0.1:9000",
		"[::]:9000":      "127.0.0.1:9000",
		"10.0.0.5:8088":  "10.0.0.5:8088",
	} {
		got, err := atakConnectAddress(listen)
		if err != nil || got != want {
			t.Errorf("atakConnectAddress(%q) = %q, %v; want %q", listen, got, err, want)
		}
	}
	if _, err := atakConnectAddress("8088"); err == nil {
		t.Error("expected an error for a listen address without a port")
	}
}

func TestATAKPref(t *testing.T) {
	pref := string(atakPref("127.0.0.1:8088"))
	for _, want := range []string{
		`name="cot_streams"`,
		`key="count" class="class java.lang.Integer">1<`,
		`key="connectString0" class="class java.lang.String">127.0.0.1:8088:tcp<`,
		`key="enabled0" class="class java.lang.Boolean">true<`,
	} {
		if !strings.Contains(pref, want) {
			t.Errorf("pref lacks %s", want)
		}
	}
}

// getRecorder answers GetEntity from a fixed entity and records pushes.
type getRecorder struct {
	pushRecorder
	existing *pb.Entity
}

func (r *getRecorder) GetEntity(_ context.Context, _ *pb.GetEntityRequest, _ ...grpc.CallOption) (*pb.GetEntityResponse, error) {
	if r.existing == nil {
		return nil, status.Error(codes.NotFound, "not found")
	}
	return &pb.GetEntityResponse{Entity: r.existing}, nil
}

func TestEnsureATAKServer(t *testing.T) {
	ctx := context.Background()
	userCfg, _ := structpb.NewStruct(map[string]any{"listen": "127.0.0.1:9000"})

	for _, tc := range []struct {
		name       string
		existing   *pb.Entity
		wantPush   bool
		wantListen string
	}{
		{"absent", nil, true, atakListen},
		{"configured by the user", &pb.Entity{Id: atakServerID, Device: &pb.DeviceComponent{Class: proto.String("tcp_server")}, Config: &pb.ConfigurationComponent{Value: userCfg}}, false, ""},
		// what a hard reset left behind: only the stopped controller's last state
		{"state only, after a reset", &pb.Entity{Id: atakServerID, Configurable: &pb.ConfigurableComponent{Label: proto.String("TCP Server")}}, true, atakListen},
		{"config kept, device lost", &pb.Entity{Id: atakServerID, Config: &pb.ConfigurationComponent{Value: userCfg}}, true, "127.0.0.1:9000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &getRecorder{existing: tc.existing}
			if err := ensureATAKServer(ctx, r, "tak.service"); err != nil {
				t.Fatal(err)
			}
			if !tc.wantPush {
				if len(r.pushed) != 0 {
					t.Fatalf("pushed %v over the user's server", r.pushed)
				}
				return
			}
			if len(r.pushed) != 1 {
				t.Fatalf("pushes = %d", len(r.pushed))
			}
			e := r.pushed[0]
			if e.GetDevice().GetClass() != "tcp_server" || e.GetDevice().GetParent() != "tak.service" || e.GetController().GetId() != "tak" {
				t.Fatalf("server = %v", e)
			}
			if got := e.GetConfig().GetValue().GetFields()["listen"].GetStringValue(); got != tc.wantListen {
				t.Fatalf("listen = %q, want %q", got, tc.wantListen)
			}
			if tc.existing == nil && !e.GetConfig().GetValue().GetFields()["self_position"].GetBoolValue() {
				t.Fatal("a new ATAK server does not take the device position from ATAK")
			}
		})
	}
}

// TestATAKServerLeavesUserPortFree: the ATAK server and a tcp_server with
// its default listen address must be able to run side by side.
func TestATAKServerLeavesUserPortFree(t *testing.T) {
	atak, err := net.Listen("tcp", atakListen)
	if err != nil {
		t.Skipf("ATAK port busy on this machine: %v", err)
	}
	defer func() { _ = atak.Close() }()
	user, err := net.Listen("tcp", tcpServerDefaultListen)
	if err != nil {
		t.Fatalf("a tcp_server on its default %s cannot bind next to the ATAK server on %s: %v", tcpServerDefaultListen, atakListen, err)
	}
	_ = user.Close()
}
