package engine

import (
	"context"
	"net"
	"net/http"
	"sync"
	"testing"

	"github.com/projectqai/hydris/pkg/memconn"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	_ "google.golang.org/grpc/encoding/gzip" // the client advertises gzip, as in the engine
)

// Builtins reach the engine over an in-memory pipe: responses to them must not
// be gzipped, although the handlers gzip for any client that accepts it.
func TestBuiltinResponsesUncompressed(t *testing.T) {
	var mu sync.Mutex
	var encodings []string
	_, world := _goconnect.NewWorldServiceHandler(NewWorldServer())
	record := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		world.ServeHTTP(w, r)
		mu.Lock()
		encodings = append(encodings, w.Header().Get("Grpc-Encoding"))
		mu.Unlock()
	})

	ln := memconn.Listen()
	srv := NewBuiltinServer(record)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return ln.DialContext(ctx) }),
	)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	if _, err := pb.NewWorldServiceClient(conn).ListEntities(context.Background(), &pb.ListEntitiesRequest{}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(encodings) != 1 || (encodings[0] != "" && encodings[0] != "identity") {
		t.Fatalf("response encodings %q, want uncompressed", encodings)
	}
}
