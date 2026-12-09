package mediaserver_test

import (
	"sync"
	"testing"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/engine"
	"google.golang.org/grpc"
)

var (
	engineOnce sync.Once
	testEng    *engine.WorldServer
	testConn   *grpc.ClientConn
	engineErr  error
)

// testEngine is one engine for the package's tests, served on the builtin
// listener, which is shared by the whole process.
func testEngine(t *testing.T) (*engine.WorldServer, *grpc.ClientConn) {
	t.Helper()
	engineOnce.Do(func() {
		testEng = engine.NewWorldServer()
		testEng.InitNodeIdentity()
		if engineErr = testEng.LoadDefaults(builtin.DefaultWorld()); engineErr != nil {
			return
		}
		srv := engine.NewBuiltinServer(engine.NewAPIMux(testEng, nil, nil, nil))
		go func() { _ = srv.Serve(builtin.GetBuiltinListener()) }()
		testConn, engineErr = builtin.BuiltinClientConn("mediaserver-test")
	})
	if engineErr != nil {
		t.Fatal(engineErr)
	}
	return testEng, testConn
}
