package rt

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	_ "net/http/pprof" // the engine serves it; registering /debug/pprof/rt must not conflict
	"strings"
	"testing"
	"time"
)

func TestTraceShowsPendingWork(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := New("")
	done := make(chan error, 1)
	go func() {
		done <- r.RunScript(ctx, "trace-test.js", `
			function poll() { return fetch("`+srv.URL+`/hang"); }
			setInterval(() => {}, 50);
			setTimeout(() => {}, 60000);
			poll();
		`)
	}()

	var dump string
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var b bytes.Buffer
		DumpTraces(&b)
		dump = b.String()
		if strings.Contains(dump, "fires=") && !strings.Contains(dump, "fires=0") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, want := range []string{
		"plugin trace-test.js",
		"fetch GET " + srv.URL + "/hang phase=http",
		"setInterval 50ms",
		"setTimeout 1m0s",
		"poll", // the fetch's JS call site
	} {
		if !strings.Contains(dump, want) {
			t.Errorf("dump lacks %q:\n%s", want, dump)
		}
	}

	cancel()
	<-done
	var b bytes.Buffer
	DumpTraces(&b)
	if strings.Contains(b.String(), "trace-test.js") {
		t.Errorf("tracer still listed after the runtime ended:\n%s", b.String())
	}
}
