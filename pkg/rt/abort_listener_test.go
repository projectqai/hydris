package rt

import (
	"testing"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/eventloop"
)

// listenerScript runs js on a new loop with the runtime's globals. The script
// reports through __out.
func listenerScript(t *testing.T, js string) <-chan string {
	t.Helper()
	loop := eventloop.NewEventLoop()
	loop.Start()
	t.Cleanup(func() { loop.Terminate() })

	out := make(chan string, 8)
	loop.RunOnLoop(func(vm *goja.Runtime) {
		setupGlobals(loop, vm, nil)
		_ = vm.Set("__out", func(call goja.FunctionCall) goja.Value {
			out <- call.Argument(0).String()
			return goja.Undefined()
		})
		if _, err := vm.RunScript("abort_listener_test.js", js); err != nil {
			out <- "script error: " + err.Error()
		}
	})
	return out
}

func listenerReports(t *testing.T, out <-chan string, want ...string) {
	t.Helper()
	for _, w := range want {
		select {
		case got := <-out:
			if got != w {
				t.Fatalf("got %q, want %q", got, w)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("no report, want %q", w)
		}
	}
}

// A listener taken back with removeEventListener does not run on abort. The
// others still do.
func TestAbortSignalRemoveEventListener(t *testing.T) {
	out := listenerScript(t, `
		const c = new AbortController();
		const gone = () => __out("gone ran");
		c.signal.addEventListener("abort", gone);
		c.signal.addEventListener("abort", () => __out("kept ran"));
		c.signal.removeEventListener("abort", gone);
		c.abort();
		__out("done");
	`)
	listenerReports(t, out, "kept ran", "done")
}

// A timed wait takes its listener back when its time is up, so a signal that
// never aborts does not keep a listener for each wait. Here the signal does
// abort in the end, and none of the taken-back listeners runs.
func TestAbortSignalTimedWaitsTakeTheirListenersBack(t *testing.T) {
	out := listenerScript(t, `
		const c = new AbortController();
		let ran = 0;
		for (let i = 0; i < 1000; i++) {
			const wake = () => ran++;
			c.signal.addEventListener("abort", wake, { once: true });
			c.signal.removeEventListener("abort", wake);
		}
		c.abort();
		__out("ran " + ran);
	`)
	listenerReports(t, out, "ran 0")
}

// A listener that an earlier listener takes back during the abort does not
// run, as an RPC client does when it unhooks from the caller's signal.
func TestAbortSignalListenerTakenBackDuringAbort(t *testing.T) {
	out := listenerScript(t, `
		const c = new AbortController();
		const second = () => __out("second ran");
		c.signal.addEventListener("abort", () => {
			__out("first ran");
			c.signal.removeEventListener("abort", second);
		});
		c.signal.addEventListener("abort", second);
		c.abort();
		__out("done");
	`)
	listenerReports(t, out, "first ran", "done")
}
