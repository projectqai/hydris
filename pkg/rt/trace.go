package rt

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja_nodejs/eventloop"
)

// Tracing of a runtime's asynchronous work, to find a plugin that stopped
// doing anything without failing: which fetches, body reads and timers are
// still pending, in which phase, since when, and from which JS call site.
//
// A watchdog logs each op once it has been stuck for too long, and
// GET /debug/pprof/rt (localhost only, served by the engine's pprof route)
// dumps the state of every running plugin.

const (
	watchdogInterval = 5 * time.Second
	// a fetch or non-streaming body read pending this long is stuck
	stuckOpAfter = 30 * time.Second
	// a timer this late, or an interval this many periods late, is stuck
	timerGrace     = 10 * time.Second
	intervalMisses = 3
	// a loop that takes this long to run a queued job is blocked
	slowLoopAfter = 2 * time.Second
	// a plugin that fetched before and has not for this long went quiet
	quietAfter = 60 * time.Second
)

type opKind string

const (
	opFetch    opKind = "fetch"
	opRead     opKind = "read"
	opBody     opKind = "body" // text() / json() / arrayBuffer()
	opTimeout  opKind = "setTimeout"
	opInterval opKind = "setInterval"
)

type traceOp struct {
	id       uint64
	kind     opKind
	detail   string
	stack    string
	started  time.Time
	phase    string
	phaseAt  time.Time
	delay    time.Duration // timers
	fires    int           // intervals
	lastFire time.Time     // intervals
	stream   bool          // a read of a streaming response may wait for long
	reported bool
}

type tracer struct {
	name    string
	started time.Time

	mu     sync.Mutex
	nextID uint64
	ops    map[uint64]*traceOp

	fetchCalls    atomic.Int64
	fetchDone     atomic.Int64
	fetchFailed   atomic.Int64
	timersFired   atomic.Int64
	intervalFires atomic.Int64
	emptyReads    atomic.Int64
	lastFetch     atomic.Int64 // unix nano
	lastTimerFire atomic.Int64 // unix nano

	lastPingOK   atomic.Int64 // unix nano of the last loop ping that ran
	pingLatency  atomic.Int64 // ns, last
	maxLatency   atomic.Int64 // ns
	pingInFlight atomic.Int64 // unix nano the pending ping was sent, 0 if none

	quietReported bool
	// set by the watchdog, cleared on the loop
	slowReported atomic.Bool

	statusMu  sync.Mutex
	statuses  map[int]int64     // HTTP status → responses
	lastFails []*failedResponse // pointers: setFailBody fills one in later
}

type failedResponse struct {
	at     time.Time
	what   string
	status int
	body   string
}

const keepFailedResponses = 8

// response records an HTTP response; the body excerpt is filled in once read.
func (t *tracer) response(what string, status int) *failedResponse {
	if t == nil {
		return nil
	}
	t.statusMu.Lock()
	defer t.statusMu.Unlock()
	if t.statuses == nil {
		t.statuses = map[int]int64{}
	}
	t.statuses[status]++
	if status >= 200 && status < 300 {
		return nil
	}
	f := &failedResponse{at: time.Now(), what: what, status: status}
	if len(t.lastFails) == keepFailedResponses {
		t.lastFails = t.lastFails[1:]
	}
	t.lastFails = append(t.lastFails, f)
	if !t.failReported(status) {
		slog.Warn("rt: request failed", "plugin", t.name, "request", what, "status", status)
	}
	return f
}

// failReported limits the log to the first failure of each status.
func (t *tracer) failReported(status int) bool { return t.statuses[status] > 1 }

func (t *tracer) setFailBody(f *failedResponse, body []byte) {
	if t == nil || f == nil {
		return
	}
	t.statusMu.Lock()
	f.body = string(body)
	t.statusMu.Unlock()
}

var tracers sync.Map // *tracer → struct{}

func newTracer(name string) *tracer {
	t := &tracer{name: name, started: time.Now(), ops: map[uint64]*traceOp{}}
	tracers.Store(t, struct{}{})
	return t
}

func (t *tracer) close() { tracers.Delete(t) }

func (t *tracer) begin(kind opKind, detail, stack, phase string) uint64 {
	if t == nil {
		return 0
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.nextID++
	t.ops[t.nextID] = &traceOp{id: t.nextID, kind: kind, detail: detail, stack: stack, started: now, phase: phase, phaseAt: now}
	return t.nextID
}

func (t *tracer) setPhase(id uint64, phase string) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if op := t.ops[id]; op != nil {
		op.phase, op.phaseAt = phase, time.Now()
	}
}

func (t *tracer) update(id uint64, fn func(*traceOp)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if op := t.ops[id]; op != nil {
		fn(op)
	}
}

func (t *tracer) end(id uint64) {
	if t == nil {
		return
	}
	t.mu.Lock()
	delete(t.ops, id)
	t.mu.Unlock()
}

// stack is the JS call site, for the op it is about to create.
func jsStack(vm *goja.Runtime) string {
	frames := vm.CaptureCallStack(8, nil)
	var b bytes.Buffer
	for i, f := range frames {
		if i > 0 {
			b.WriteString(" < ")
		}
		f.Write(&b)
	}
	return b.String()
}

// watch pings the loop and reports stuck ops until ctx ends.
func (t *tracer) watch(ctx context.Context, loop *eventloop.EventLoop) {
	tick := time.NewTicker(watchdogInterval)
	defer tick.Stop()
	t.lastPingOK.Store(time.Now().UnixNano())
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		now := time.Now()
		if sent := t.pingInFlight.Load(); sent != 0 {
			if late := now.Sub(time.Unix(0, sent)); late > slowLoopAfter && t.slowReported.CompareAndSwap(false, true) {
				slog.Warn("rt: event loop not running queued jobs", "plugin", t.name, "for", late.Round(time.Millisecond))
			}
		} else {
			t.pingInFlight.Store(now.UnixNano())
			loop.RunOnLoop(func(*goja.Runtime) {
				sent := t.pingInFlight.Swap(0)
				lat := time.Now().UnixNano() - sent
				t.pingLatency.Store(lat)
				if lat > t.maxLatency.Load() {
					t.maxLatency.Store(lat)
				}
				t.lastPingOK.Store(time.Now().UnixNano())
				if t.slowReported.CompareAndSwap(true, false) {
					slog.Info("rt: event loop running again", "plugin", t.name)
				}
			})
		}
		t.reportStuck(now)
	}
}

func (t *tracer) reportStuck(now time.Time) {
	var stuck []traceOp
	t.mu.Lock()
	for _, op := range t.ops {
		if op.reported || !op.stuck(now) {
			continue
		}
		op.reported = true
		stuck = append(stuck, *op)
	}
	t.mu.Unlock()
	for _, op := range stuck {
		slog.Warn("rt: async op stuck", "plugin", t.name, "op", op.kind, "detail", op.detail,
			"phase", op.phase, "phase_for", now.Sub(op.phaseAt).Round(time.Millisecond),
			"age", now.Sub(op.started).Round(time.Millisecond), "js", op.stack)
	}
	if last := t.lastFetch.Load(); last != 0 {
		quiet := now.Sub(time.Unix(0, last))
		if quiet > quietAfter && !t.quietReported {
			t.quietReported = true
			slog.Warn("rt: plugin stopped calling fetch", "plugin", t.name, "for", quiet.Round(time.Second),
				"fetch_calls", t.fetchCalls.Load(), "timers_fired", t.timersFired.Load(),
				"interval_fires", t.intervalFires.Load(), "pending", t.pendingSummary())
		} else if quiet <= quietAfter {
			t.quietReported = false
		}
	}
}

func (op *traceOp) stuck(now time.Time) bool {
	switch op.kind {
	case opFetch, opBody:
		return now.Sub(op.started) > stuckOpAfter
	case opRead:
		// a streaming read waits for the server; only its Go→JS handoff can stick
		if op.stream && op.phase == "io" {
			return false
		}
		return now.Sub(op.phaseAt) > stuckOpAfter
	case opTimeout:
		return now.Sub(op.started) > op.delay+timerGrace
	case opInterval:
		last := op.lastFire
		if last.IsZero() {
			last = op.started
		}
		return now.Sub(last) > intervalMisses*op.delay+timerGrace
	}
	return false
}

func (t *tracer) pendingSummary() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	counts := map[string]int{}
	for _, op := range t.ops {
		counts[string(op.kind)+"/"+op.phase]++
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b bytes.Buffer
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%d ", k, counts[k])
	}
	return b.String()
}

func (t *tracer) dump(w io.Writer, now time.Time) {
	ago := func(ns int64) string {
		if ns == 0 {
			return "never"
		}
		return now.Sub(time.Unix(0, ns)).Round(time.Millisecond).String() + " ago"
	}
	fmt.Fprintf(w, "plugin %s  (up %s)\n", t.name, now.Sub(t.started).Round(time.Second))
	fmt.Fprintf(w, "  loop: last ping ran %s, latency %s (max %s), ping pending %v\n",
		ago(t.lastPingOK.Load()), time.Duration(t.pingLatency.Load()).Round(time.Microsecond),
		time.Duration(t.maxLatency.Load()).Round(time.Microsecond), t.pingInFlight.Load() != 0)
	fmt.Fprintf(w, "  fetch: %d calls, %d responses, %d failed, last call %s\n",
		t.fetchCalls.Load(), t.fetchDone.Load(), t.fetchFailed.Load(), ago(t.lastFetch.Load()))
	t.statusMu.Lock()
	codes := make([]int, 0, len(t.statuses))
	for c := range t.statuses {
		codes = append(codes, c)
	}
	sort.Ints(codes)
	fmt.Fprintf(w, "  responses by status:")
	for _, c := range codes {
		fmt.Fprintf(w, " %d=%d", c, t.statuses[c])
	}
	fmt.Fprintln(w)
	for _, f := range t.lastFails {
		fmt.Fprintf(w, "   failed %s ago: %d %s %q\n", now.Sub(f.at).Round(time.Millisecond), f.status, f.what, f.body)
	}
	t.statusMu.Unlock()
	fmt.Fprintf(w, "  timers: %d timeouts fired, %d interval fires, last %s, empty body reads %d\n",
		t.timersFired.Load(), t.intervalFires.Load(), ago(t.lastTimerFire.Load()), t.emptyReads.Load())

	t.mu.Lock()
	ops := make([]traceOp, 0, len(t.ops))
	for _, op := range t.ops {
		ops = append(ops, *op)
	}
	t.mu.Unlock()
	sort.Slice(ops, func(i, j int) bool { return ops[i].id < ops[j].id })
	fmt.Fprintf(w, "  pending ops: %d\n", len(ops))
	for _, op := range ops {
		extra := ""
		switch op.kind {
		case opTimeout:
			extra = fmt.Sprintf(" delay=%s", op.delay)
		case opInterval:
			extra = fmt.Sprintf(" period=%s fires=%d last=%s", op.delay, op.fires,
				func() string {
					if op.lastFire.IsZero() {
						return "never"
					}
					return now.Sub(op.lastFire).Round(time.Millisecond).String() + " ago"
				}())
		case opRead:
			if op.stream {
				extra = " stream"
			}
		}
		flag := ""
		if op.stuck(now) {
			flag = "  STUCK"
		}
		fmt.Fprintf(w, "   #%d %s %s phase=%s (%s) age=%s%s%s\n      js: %s\n",
			op.id, op.kind, op.detail, op.phase, now.Sub(op.phaseAt).Round(time.Millisecond),
			now.Sub(op.started).Round(time.Millisecond), extra, flag, op.stack)
	}
}

// DumpTraces writes the state of every running plugin runtime.
func DumpTraces(w io.Writer) {
	var all []*tracer
	tracers.Range(func(k, _ any) bool {
		all = append(all, k.(*tracer))
		return true
	})
	sort.Slice(all, func(i, j int) bool { return all[i].name < all[j].name })
	now := time.Now()
	for _, t := range all {
		t.dump(w, now)
		fmt.Fprintln(w)
	}
}

func init() {
	// The engine serves http.DefaultServeMux under /debug/pprof/, localhost only.
	http.HandleFunc("GET /debug/pprof/rt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		DumpTraces(w)
	})
}

// traceTimers wraps setTimeout/setInterval/clear* so pending timers are
// visible with their call site, and late ones are reported.
func traceTimers(vm *goja.Runtime, t *tracer) {
	ids := map[any]uint64{} // timer handle → op id; only touched on the loop

	wrap := func(name string, kind opKind, repeating bool) {
		orig, ok := goja.AssertFunction(vm.Get(name))
		if !ok {
			return
		}
		_ = vm.Set(name, func(call goja.FunctionCall) goja.Value {
			cb, ok := goja.AssertFunction(call.Argument(0))
			if !ok {
				v, _ := orig(goja.Undefined(), call.Arguments...)
				return v
			}
			delay := time.Duration(call.Argument(1).ToInteger()) * time.Millisecond
			id := t.begin(kind, delay.String(), jsStack(vm), "pending")
			t.update(id, func(op *traceOp) { op.delay = delay })
			var handle any
			wrapped := func(fc goja.FunctionCall) goja.Value {
				now := time.Now()
				t.lastTimerFire.Store(now.UnixNano())
				if repeating {
					t.intervalFires.Add(1)
					t.update(id, func(op *traceOp) { op.fires++; op.lastFire = now; op.reported = false })
				} else {
					t.timersFired.Add(1)
					t.end(id)
					delete(ids, handle)
				}
				v, err := cb(fc.This, fc.Arguments...)
				if err != nil {
					panic(err)
				}
				return v
			}
			args := append([]goja.Value{vm.ToValue(wrapped)}, call.Arguments[1:]...)
			v, err := orig(goja.Undefined(), args...)
			if err != nil {
				panic(err)
			}
			if v != nil {
				handle = v.Export()
				ids[handle] = id
			}
			return v
		})
	}
	unwrap := func(name string) {
		orig, ok := goja.AssertFunction(vm.Get(name))
		if !ok {
			return
		}
		_ = vm.Set(name, func(call goja.FunctionCall) goja.Value {
			h := call.Argument(0)
			if h != nil && !goja.IsUndefined(h) && !goja.IsNull(h) {
				k := h.Export()
				if id, ok := ids[k]; ok {
					t.end(id)
					delete(ids, k)
				}
			}
			v, _ := orig(goja.Undefined(), call.Arguments...)
			return v
		})
	}
	wrap("setTimeout", opTimeout, false)
	wrap("setInterval", opInterval, true)
	unwrap("clearTimeout")
	unwrap("clearInterval")
}
