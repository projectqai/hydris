package streamwrite_test

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/projectqai/hydris/engine"
	"github.com/projectqai/hydris/goclient"
	"github.com/projectqai/hydris/pkg/streamwrite"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func testClient(t *testing.T) pb.StreamServiceClient {
	t.Helper()
	eng := engine.NewWorldServer()
	eng.InitNodeIdentity()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := engine.NewBuiltinServer(engine.NewAPIMux(eng, nil, nil, nil))
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := goclient.ConnectURL(context.Background(), ln.Addr().String(), "")
	if err != nil {
		t.Fatal(err)
	}
	return pb.NewStreamServiceClient(c)
}

func image(id, data string) *pb.Entity {
	return &pb.Entity{Id: id, Image: &pb.ImageComponent{Encoding: &pb.ImageComponent_Codec{Codec: &pb.ImageCodec{Type: "text/plain"}}, Data: []byte(data)}}
}

// Values written through one session reach a reader in order with the
// fresh they were given; a value of a new scope reopens the session, and a
// write the engine refuses fails alone: the next one opens anew.
func TestWriter(t *testing.T) {
	sb := testClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	rd, err := sb.OpenRead(ctx, &pb.OpenStream{Read: []*pb.StreamScope{
		{EntityId: "a", Component: pb.EntityComponent_EntityComponentImage},
		{EntityId: "b", Component: pb.EntityComponent_EntityComponentImage},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rd.Recv(); err != nil { // opened
		t.Fatal(err)
	}

	w := streamwrite.New(sb)
	defer w.Close()
	at := time.Now()
	fresh, err := w.Write(ctx, image("a", "1"))
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh) != 1 || fresh[0].AsTime().Before(at) {
		t.Fatalf("fresh %v", fresh)
	}
	given := &pb.Entity{Id: "a", Image: &pb.ImageComponent{Data: []byte("2")}, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(at.Add(time.Second))}}
	if fresh, err := w.Write(ctx, given); err != nil || !fresh[0].AsTime().Equal(at.Add(time.Second)) {
		t.Fatalf("a value's own fresh: %v %v", fresh, err)
	}
	if _, err := w.Write(ctx, image("b", "3")); err != nil {
		t.Fatalf("a new scope: %v", err)
	}
	// a value without a component is refused, and only it
	if _, err := w.Write(ctx, &pb.Entity{Id: "a", Image: &pb.ImageComponent{Data: []byte("x")}}, &pb.Entity{Id: "a"}); err == nil {
		t.Fatal("a value without a component was taken")
	}
	if _, err := w.Write(ctx, image("a", "4")); err != nil {
		t.Fatalf("after a refused write: %v", err)
	}

	var got []string
	for len(got) < 4 {
		resp, err := rd.Recv()
		if err != nil {
			t.Fatalf("read after %v: %v", got, err)
		}
		for _, v := range resp.GetValues().GetValues() {
			got = append(got, v.GetId()+string(v.GetImage().GetData()))
		}
	}
	if want := []string{"a1", "a2", "b3", "a4"}; !slices.Equal(got, want) {
		t.Errorf("read %v, want %v", got, want)
	}
}
