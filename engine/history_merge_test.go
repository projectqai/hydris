package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/builtin/artifacts"
	"github.com/projectqai/hydris/engine/history"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// startTestRecorder starts w's recorder on its own JetStream store. It is
// stopped, and the server closed, before the directory is removed.
func startTestRecorder(t testing.TB, w *WorldServer, o history.Options) {
	t.Helper()
	if w.historyDir == "" {
		w.historyDir = t.TempDir()
	}
	if o.Dir == "" {
		o.Dir = w.historyDir
	}
	stop := make(chan struct{})
	if err := w.startRecorder(o, stop); err != nil {
		t.Fatal(err)
	}
	r := w.history
	t.Cleanup(func() {
		close(stop)
		<-r.Done()
	})
}

// recordingWorld is a node that records, with its first keyframe taken.
func recordingWorld(t testing.TB, node string) *WorldServer {
	t.Helper()
	w := NewWorldServer()
	w.nodeID = node
	startTestRecorder(t, w, history.Options{KeyframeInterval: time.Hour})
	time.Sleep(30 * time.Millisecond)
	return w
}

func pushTo(t testing.TB, w *WorldServer, es ...*pb.Entity) {
	t.Helper()
	if _, err := w.Push(context.Background(), connect.NewRequest(&pb.EntityChangeRequest{Changes: es})); err != nil {
		t.Fatal(err)
	}
}

// step returns a time between what happened before and after it.
func step() time.Time {
	time.Sleep(15 * time.Millisecond)
	at := time.Now()
	time.Sleep(15 * time.Millisecond)
	return at
}

// exportHistoryOf downloads a node's history as GET /history/export does.
func exportHistoryOf(t *testing.T, w *WorldServer) []byte {
	t.Helper()
	w.history.Flush()
	rec := httptest.NewRecorder()
	handleHistoryExport(w).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, historyExportPath, nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/x-mcap" ||
		!strings.Contains(rec.Header().Get("Content-Disposition"), ".mcap") {
		t.Fatalf("export: %d %s %s", rec.Code, rec.Header().Get("Content-Type"), rec.Header().Get("Content-Disposition"))
	}
	return rec.Body.Bytes()
}

// importHistoryTo adds a download to a node's history as POST
// /history/import does.
func importHistoryTo(t *testing.T, w *WorldServer, pack []byte) {
	t.Helper()
	rec := httptest.NewRecorder()
	handleHistoryImport(w).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, historyImportPath, bytes.NewReader(pack)))
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("import: %d %s", rec.Code, rec.Body.String())
	}
	// the last line: what is recorded now, its span as times
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	var result struct {
		Messages     uint64    `json:"messages"`
		From         time.Time `json:"from"`
		To           time.Time `json:"to"`
		Recording    string    `json:"recording"`
		ImportedFrom time.Time `json:"imported_from"`
		ImportedTo   time.Time `json:"imported_to"`
	}
	last := []byte(lines[len(lines)-1])
	if err := json.Unmarshal(last, &result); err != nil ||
		result.Messages == 0 || result.From.IsZero() || result.To.Before(result.From) ||
		result.Recording == "" || result.ImportedFrom.IsZero() || result.ImportedTo.Before(result.ImportedFrom) ||
		result.ImportedFrom.Before(result.From) || result.ImportedTo.After(result.To) {
		t.Fatalf("import result %s: %+v %v", last, result, err)
	}
}

// stateAt is id → entity at t.
func stateAt(t *testing.T, r *history.Recorder, at time.Time) map[string]*pb.Entity {
	t.Helper()
	ents, _, err := r.LatestAt(context.Background(), uint64(at.UnixNano()), history.Fresh)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]*pb.Entity{}
	for _, e := range ents {
		out[e.Id] = e
	}
	return out
}

func ver(id string, fresh time.Time, until time.Duration) *pb.Entity {
	e := &pb.Entity{Id: id, Lifetime: &pb.Lifetime{Fresh: timestamppb.New(fresh)}}
	if until > 0 {
		e.Lifetime.Until = timestamppb.New(fresh.Add(until))
	}
	return e
}

func withGeo(e *pb.Entity, lat float64) *pb.Entity {
	e.Geo = &pb.GeoSpatialComponent{Latitude: lat}
	return e
}

// GET /history/export downloads the history as MCAP, which POST
// /history/import adds to another node's history as it was.
func TestHistoryExportRoundTrip(t *testing.T) {
	a := recordingWorld(t, "a")
	pushTo(t, a, withGeo(&pb.Entity{Id: "from.a"}, 7))
	t1 := step()
	pack := exportHistoryOf(t, a)

	b := recordingWorld(t, "b")
	importHistoryTo(t, b, pack)
	if got := stateAt(t, b.history, t1)["from.a"]; got.GetGeo().GetLatitude() != 7 {
		t.Fatalf("after round trip: %v", got)
	}
	bad := httptest.NewRecorder()
	handleHistoryImport(b).ServeHTTP(bad, httptest.NewRequest(http.MethodPost, historyImportPath, strings.NewReader("not mcap")))
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("not a pack: %d", bad.Code)
	}

	if f := buildHTTPActivation(evalCtx{actor: anonymousEntity}, http.MethodGet, historyExportPath)["is"].(map[string]bool); !f["list"] || !f["read"] || f["write"] {
		t.Fatalf("export flags %v", f)
	}
}

// Two nodes' histories side by side: their own entities next to each
// other, a shared one merged per component as the engine merges what it is
// sent, the fresher version of a component winning.
func TestMergeDifferentNodes(t *testing.T) {
	a, b := recordingWorld(t, "a"), recordingWorld(t, "b")
	now := time.Now()
	pushTo(t, a, withGeo(ver("a1", now, time.Hour), 10), withGeo(ver("s", now, time.Hour), 1))
	t1 := step()
	label := "named by B"
	s := ver("s", time.Now(), time.Hour)
	s.Label = &label
	pushTo(t, b, withGeo(ver("b1", time.Now(), time.Hour), 20), s)
	t2 := step()
	pushTo(t, a, withGeo(ver("s", time.Now(), time.Hour), 3))
	t3 := step()

	importHistoryTo(t, a, exportHistoryOf(t, b))
	if got := stateAt(t, a.history, t1); got["s"].GetGeo().GetLatitude() != 1 || got["a1"] == nil || got["b1"] != nil {
		t.Fatalf("at t1: %v", got)
	}
	if got := stateAt(t, a.history, t2); got["s"].GetGeo().GetLatitude() != 1 || got["s"].GetLabel() != label || got["b1"] == nil {
		t.Fatalf("at t2: %v", got["s"])
	}
	if got := stateAt(t, a.history, t3)["s"]; got.GetGeo().GetLatitude() != 3 || got.GetLabel() != label {
		t.Fatalf("at t3: %v", got)
	}
}

// A staler copy recorded later, the same otherwise, loses: the merged
// entity keeps the fresher version's until.
func TestMergerKeepsTheFresherOfEqualContent(t *testing.T) {
	t0 := time.Now()
	a := withGeo(ver("x", t0.Add(12*time.Second), 28*time.Second), 1) // until t0+40
	b := withGeo(ver("x", t0.Add(10*time.Second), 10*time.Second), 1) // until t0+20
	got := historyMerger{}.Merge([]*pb.Entity{a, b})
	if !got.GetLifetime().GetUntil().AsTime().Equal(t0.Add(40 * time.Second)) {
		t.Fatalf("until %v, want the fresher version's", got.GetLifetime().GetUntil().AsTime())
	}
}

// diagnosticDumpOf exports a node's diagnostic dump.
func diagnosticDumpOf(t *testing.T, w *WorldServer, ring *LogRing) []byte {
	t.Helper()
	if w.history != nil {
		w.history.Flush()
	}
	rec := httptest.NewRecorder()
	handleMissionExport(w, ring, exportOpts{IncludeDiagnostic: true, AllEntities: true}).
		ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/diagnostic/export", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("diagnostic export: %d", rec.Code)
	}
	return rec.Body.Bytes()
}

// Loading a dump loads its world, and its history replaces this node's,
// so the loaded world can be scrubbed back through what led to it.
func TestLoadMissionDump(t *testing.T) {
	a := recordingWorld(t, "a")
	pushTo(t, a, &pb.Entity{Id: "froma", Label: ptr("a")}, withGeo(&pb.Entity{Id: "ta"}, 1))
	t1 := step()
	dump := diagnosticDumpOf(t, a, nil)

	initBuiltins(t)
	store, err := artifacts.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	artifacts.Server = artifacts.NewArtifactServer(store, nil)
	t.Cleanup(func() { artifacts.Server = nil })
	ctx := context.Background()
	_ = store.Put(ctx, "a.mcap", bytes.NewReader(dump))

	w := recordingWorld(t, "testnode")
	pushTo(t, w, &pb.Entity{Id: "before", Label: ptr("replaced")})
	resp, err := w.LoadMission(ctx, connect.NewRequest(&pb.LoadMissionRequest{ArtifactId: "a.mcap"}))
	if err != nil || resp.Msg.Error != nil {
		t.Fatalf("load: %v %v", err, resp.Msg.GetError())
	}
	if _, err := w.GetEntity(ctx, connect.NewRequest(&pb.GetEntityRequest{Id: "froma"})); err != nil {
		t.Fatalf("froma not loaded: %v", err)
	}
	got := stateAt(t, w.history, t1)
	if got["ta"] == nil || got["before"] != nil {
		t.Fatalf("history at t1: %v", got)
	}
}

// POST /history/import through the real policy: an outside caller is denied
// by default, admin (localhost) is allowed, and so is a device whose own
// policy makes an exception for is.changehistory.
func TestHistoryImportPolicy(t *testing.T) {
	src := recordingWorld(t, "src")
	pushTo(t, src, withGeo(&pb.Entity{Id: "x"}, 1))
	pack := exportHistoryOf(t, src)

	w := NewWorldServer()
	w.nodeID = "testnode"
	for _, e := range []*pb.Entity{
		defaultEntity(t, authzPolicyEntity),
		defaultEntity(t, "admin.actor"),
		defaultEntity(t, "auth:anonymous"),
		// identities by address, as an mTLS rule would resolve them
		{Id: authnPolicyEntity, Policy: &pb.PolicyComponent{Rules: []*pb.PolicyRule{
			{Cel: celStr(`source.address == "10.0.0.7" ? "device.remote" : ""`)},
			{Cel: celStr(`source.address == "10.0.0.8" ? "device.other" : ""`)},
			{Cel: celStr(`(is.local || is.builtin) ? "admin.actor" : ""`)},
			{Cel: celStr(`"auth:anonymous"`)},
		}}},
		{Id: "device.remote", Policy: &pb.PolicyComponent{Rules: []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionAllow, Cel: celStr(`is.changehistory`)},
		}}},
		{Id: "device.other", Policy: &pb.PolicyComponent{Rules: []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionAllow, Cel: celStr(`is.write && change.id == actor.id`)},
		}}},
	} {
		w.initEntity(e)
	}
	pe := NewPolicyEvaluator(w)
	pe.Rebuild()
	startTestRecorder(t, w, history.Options{KeyframeInterval: time.Hour})
	h := pe.Middleware(handleHistoryImport(w))

	for addr, want := range map[string]int{
		"10.0.0.9:4000":  http.StatusForbidden, // anonymous, from outside
		"10.0.0.8:4000":  http.StatusForbidden, // a device without the exception
		"10.0.0.7:4000":  http.StatusOK,        // the device with it
		"127.0.0.1:4000": http.StatusOK,        // admin
	} {
		req := httptest.NewRequest(http.MethodPost, historyImportPath, bytes.NewReader(pack))
		req.RemoteAddr = addr
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: status %d, want %d (%s)", addr, rec.Code, want, rec.Body)
		}
	}
}

// LoadMission is admin only in the default policy, whatever an actor's own
// policy allows: it resets the node.
func TestDefaultPolicy_LoadMissionAdminOnly(t *testing.T) {
	pe := testPolicyEvaluator(map[string]*pb.Entity{
		"admin.actor":    defaultEntity(t, "admin.actor"),
		"auth:anonymous": defaultEntity(t, "auth:anonymous"),
		"generous.actor": {Id: "generous.actor", Policy: &pb.PolicyComponent{Rules: []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionAllow},
		}}},
	})
	rules := pe.compileChain(defaultPolicy(t))
	verdict := func(actor, proc string) policyVerdict {
		ec := evalCtx{peer: peerContext{address: "10.0.0.1", port: "5000"}, actor: actor}
		return pe.evalChain(rules, buildGRPCActivation(ec, isReadFlags(proc), &pb.Entity{}), 0)
	}
	load := _goconnect.WorldServiceLoadMissionProcedure
	for actor, want := range map[string]policyVerdict{
		"auth:anonymous": verdictDeny,
		"generous.actor": verdictDeny,
		"admin.actor":    verdictAllow,
	} {
		if v := verdict(actor, load); v != want {
			t.Errorf("%s LoadMission: %v, want %v", actor, v, want)
		}
	}
	// other writes keep their defaults
	if v := verdict("auth:anonymous", _goconnect.WorldServiceListEntitiesProcedure); v != verdictAllow {
		t.Errorf("anonymous list: %v", v)
	}
}

// Deleting the recorded history changes it, as an import does: denied by
// default to an outside caller, allowed to admin and to an actor whose own
// policy allows is.changehistory, which does not let it reset the node.
func TestDefaultPolicy_HistoryClear(t *testing.T) {
	pe := testPolicyEvaluator(map[string]*pb.Entity{
		"admin.actor":    defaultEntity(t, "admin.actor"),
		"auth:anonymous": defaultEntity(t, "auth:anonymous"),
		"archivist.actor": {Id: "archivist.actor", Policy: &pb.PolicyComponent{Rules: []*pb.PolicyRule{
			{Action: pb.PolicyAction_PolicyActionAllow, Cel: celStr(`is.changehistory`)},
			{Action: pb.PolicyAction_PolicyActionDeny},
		}}},
	})
	rules := pe.compileChain(defaultPolicy(t))
	verdict := func(actor, proc string) policyVerdict {
		ec := evalCtx{peer: peerContext{address: "10.0.0.1", port: "5000"}, actor: actor}
		return pe.evalChain(rules, buildGRPCActivation(ec, isReadFlags(proc), &pb.Entity{}), 0)
	}
	for actor, want := range map[string]policyVerdict{
		"auth:anonymous":  verdictDeny,
		"archivist.actor": verdictAllow,
		"admin.actor":     verdictAllow,
	} {
		if v := verdict(actor, _goconnect.HistoryServiceClearProcedure); v != want {
			t.Errorf("%s Clear: %v, want %v", actor, v, want)
		}
	}
	if v := verdict("archivist.actor", _goconnect.WorldServiceHardResetProcedure); v != verdictDeny {
		t.Errorf("archivist HardReset: %v", v)
	}
}

// brokenBody is an upload that stops arriving after n bytes.
type brokenBody struct {
	b []byte
	n int
}

func (r *brokenBody) Read(p []byte) (int, error) {
	if r.n <= 0 {
		return 0, errors.New("connection reset")
	}
	k := copy(p, r.b[:min(len(r.b), r.n)])
	r.b, r.n = r.b[k:], r.n-k
	return k, nil
}

// An import merges the upload as it arrives; one that stops arriving
// keeps nothing of it, and the same file sent whole is imported after.
func TestHistoryImportAbandonedKeepsNothing(t *testing.T) {
	a := recordingWorld(t, "a")
	for i := range 20 {
		pushTo(t, a, withGeo(&pb.Entity{Id: "from.a"}, float64(i)))
	}
	pack := exportHistoryOf(t, a)

	b := recordingWorld(t, "b")
	before := b.history.Stats().Segments
	rec := httptest.NewRecorder()
	handleHistoryImport(b).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, historyImportPath, &brokenBody{b: pack, n: len(pack) * 2 / 3}))
	if rec.Code == http.StatusOK {
		t.Fatalf("an abandoned upload imported: %s", rec.Body.String())
	}
	if got := b.history.Stats().Segments; got != before {
		t.Fatalf("%d recordings after an abandoned upload, want %d", got, before)
	}
	importHistoryTo(t, b, pack)
	if got := b.history.Stats().Segments; got != before+1 {
		t.Fatalf("%d recordings after the whole upload, want %d", got, before+1)
	}
}

// An expiry is placed on the fresh timeline when it was accepted, as the
// recorder stores it, not at its entity's last fresh.
func TestChangeTimeExpiry(t *testing.T) {
	old, now := time.Unix(100, 0), time.Unix(200, 0)
	e := &pb.Entity{Id: "a", Lifetime: &pb.Lifetime{Fresh: timestamppb.New(old)}}
	exp := &pb.EntityChangeEvent{Entity: e, T: pb.EntityChange_EntityChangeExpired, Now: timestamppb.New(now)}
	upd := &pb.EntityChangeEvent{Entity: e, T: pb.EntityChange_EntityChangeUpdated, Now: timestamppb.New(now)}
	for _, tl := range []pb.HistoryTimeline{pb.HistoryTimeline_HistoryTimelineFresh, pb.HistoryTimeline_HistoryTimelineAccepted} {
		if got := changeTime(exp, tl); got != uint64(now.UnixNano()) {
			t.Errorf("%v: expiry at %d, want %d", tl, got, now.UnixNano())
		}
	}
	if got := changeTime(upd, pb.HistoryTimeline_HistoryTimelineFresh); got != uint64(old.UnixNano()) {
		t.Errorf("update on fresh at %d, want its fresh", got)
	}
}
