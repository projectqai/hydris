package rt

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/eventloop"
)

// abortScript runs js on a new loop with the runtime's globals and fetch.
// The script reports through __out.
func abortScript(t *testing.T, js string, vars map[string]any) <-chan string {
	t.Helper()
	loop := eventloop.NewEventLoop()
	loop.Start()
	t.Cleanup(func() { loop.Terminate() })

	out := make(chan string, 8)
	loop.RunOnLoop(func(vm *goja.Runtime) {
		setupGlobals(loop, vm, nil)
		setupFetch(loop, vm, "", nil, nil)
		for name, v := range vars {
			_ = vm.Set(name, v)
		}
		_ = vm.Set("__out", func(call goja.FunctionCall) goja.Value {
			out <- call.Argument(0).String()
			return goja.Undefined()
		})
		if _, err := vm.RunScript("abort_timeout_test.js", js); err != nil {
			out <- "script error: " + err.Error()
		}
	})
	return out
}

func abortRecv(t *testing.T, out <-chan string, within time.Duration) string {
	t.Helper()
	select {
	case s := <-out:
		return s
	case <-time.After(within):
		t.Fatalf("no report within %s", within)
		return ""
	}
}

// Once its time is up, a timeout signal reads aborted, holds an Error named
// TimeoutError as its reason, and runs its abort listeners.
func TestAbortSignalTimeoutAborts(t *testing.T) {
	out := abortScript(t, `
		const signal = AbortSignal.timeout(50);
		__out("at once: " + signal.aborted);
		signal.addEventListener("abort", () => __out("abort: " + signal.aborted + " " + signal.reason.name + " " + (signal.reason instanceof Error)));
	`, nil)

	if got := abortRecv(t, out, time.Second); got != "at once: false" {
		t.Fatalf("got %q", got)
	}
	if got := abortRecv(t, out, 2*time.Second); got != "abort: true TimeoutError true" {
		t.Fatalf("got %q", got)
	}
}

// An RPC client gives fetch a signal of its own for each call, which follows
// the caller's signal through its abort event. With a timeout signal from the
// caller, a slow call stops when the time is up.
func TestAbortSignalTimeoutStopsAFetchThatFollowsIt(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(5 * time.Second):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()

	start := time.Now()
	out := abortScript(t, `
		const own = new AbortController();
		AbortSignal.timeout(100).addEventListener("abort", () => own.abort());
		fetch(__url, { signal: own.signal }).then(() => __out("answered"), () => __out("stopped"));
	`, map[string]any{"__url": srv.URL})

	if got := abortRecv(t, out, 4*time.Second); got != "stopped" {
		t.Fatalf("got %q", got)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("stopped after %s, want about 100ms", took)
	}
}
