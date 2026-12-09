package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/builtin/artifacts"
	"github.com/projectqai/hydris/pkg/media/testvideo"
	"github.com/projectqai/hydris/pkg/missionpkg"
	pb "github.com/projectqai/proto/go"
	"github.com/projectqai/proto/go/_goconnect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// A diagnostic export is one MCAP: the recorded history, plus world,
// index, logs and artifacts as attachments. A mission pack stays a zip
// without history.
func TestDiagnosticExportIsOneMCAP(t *testing.T) {
	store, err := artifacts.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	artifacts.Server = artifacts.NewArtifactServer(store, nil)
	t.Cleanup(func() { artifacts.Server = nil })
	if err := store.Put(context.Background(), "file1", strings.NewReader("artifact bytes")); err != nil {
		t.Fatal(err)
	}

	w := recordingWorld(t, "testnode")
	pushTo(t, w, &pb.Entity{Id: "file1", Artifact: &pb.ArtifactComponent{Id: "file1"}}) //nolint:staticcheck // SA1019
	for i := range 30 {
		pushTo(t, w, &pb.Entity{Id: "track1", Label: proto.String("t"), Geo: &pb.GeoSpatialComponent{Latitude: float64(i)}})
	}
	w.history.RecordLogs(uint64(time.Now().UnixNano()), []byte("a log record"))
	ring := &LogRing{}
	_, _ = ring.Write([]byte("a log line\n"))

	data := diagnosticDumpOf(t, w, ring)
	out, err := missionpkg.Unpack(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.World, []byte("track1")) || out.Index.Diagnostic == nil {
		t.Fatalf("missing world/index: world=%d diag=%v", len(out.World), out.Index.Diagnostic)
	}
	if out.History == nil || out.History.Logs != 1 || out.History.Messages < 32 {
		t.Fatalf("history: %+v", out.History)
	}
	if len(out.Artifacts) != 1 || out.Artifacts[0].ID != "file1" || string(out.Artifacts[0].Data) != "artifact bytes" {
		t.Fatalf("artifacts: %+v", out.Artifacts)
	}

	// mission packs are unchanged: a zip, no history
	rec := httptest.NewRecorder()
	handleMissionExport(w, ring, exportOpts{}).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/mission/export", nil))
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Fatalf("mission pack content type %q", ct)
	}
	zipped := rec.Body.Bytes()
	mp, err := missionpkg.Unpack(context.Background(), bytes.NewReader(zipped), int64(len(zipped)))
	if err != nil || mp.History != nil {
		t.Fatalf("mission pack: err %v history %+v", err, mp.History)
	}
}

// An artifact is not kept beyond its lifetime: once it expired and its file
// was deleted, it is neither served nor in a diagnostic dump.
func TestExpiredArtifactNotKept(t *testing.T) {
	store, err := artifacts.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	artifacts.Server = artifacts.NewArtifactServer(store, nil)
	t.Cleanup(func() { artifacts.Server = nil })

	w := recordingWorld(t, "testnode")
	blob := []byte("evidence bytes")
	if err := store.Put(context.Background(), "evidence1", bytes.NewReader(blob)); err != nil {
		t.Fatal(err)
	}
	pushTo(t, w, &pb.Entity{Id: "evidence1", Artifact: &pb.ArtifactComponent{
		Id: "evidence1", ContentType: "audio/wav", Sha256: proto.String("abc"), SizeBytes: proto.Int64(int64(len(blob))), //nolint:staticcheck // SA1019
	}})
	get := func() int {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/artifacts/evidence1", nil)
		req.SetPathValue("id", "evidence1")
		rec := httptest.NewRecorder()
		handleArtifactGet(w).ServeHTTP(rec, req)
		return rec.Code
	}
	if code := get(); code != http.StatusOK {
		t.Fatalf("GET live artifact: %d", code)
	}
	if _, err := w.ExpireEntity(context.Background(), connect.NewRequest(&pb.ExpireEntityRequest{Id: "evidence1"})); err != nil {
		t.Fatal(err)
	}
	w.GC()
	if code := get(); code != http.StatusNotFound {
		t.Fatalf("GET expired artifact: %d", code)
	}
	data := diagnosticDumpOf(t, w, nil)
	out, err := missionpkg.Unpack(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range out.Artifacts {
		if a.ID == "evidence1" {
			t.Fatal("the expired artifact's file is in the dump")
		}
	}
}

// readRecorded reads the video frames of an entity back through the
// history service.
func readRecorded(t *testing.T, c _goconnect.HistoryServiceClient, entity string, from time.Time, keyframe bool) []*pb.Entity {
	t.Helper()
	var out []*pb.Entity
	for _, rf := range readJoined(t, c, entity, from, keyframe) {
		out = append(out, rf.GetEvent().GetEntity())
	}
	return out
}

// readJoined reads video frames back with their detections.
func readJoined(t *testing.T, c _goconnect.HistoryServiceClient, entity string, from time.Time, keyframe bool) []*pb.RecordedSample {
	t.Helper()
	s, err := c.ReadStream(context.Background(), connect.NewRequest(&pb.HistoryReadStreamRequest{
		EntityId: entity, Component: pb.EntityComponent_EntityComponentVideoFrame, From: timestamppb.New(from), Keyframe: keyframe,
	}))
	if err != nil {
		t.Fatal(err)
	}
	var out []*pb.RecordedSample
	for s.Receive() {
		out = append(out, s.Msg().GetSamples()...)
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every sample the engine accepts is recorded, and can be read back from a
// keyframe, each with exactly the detections citing it. Exported and
// imported elsewhere, the samples are there to read, with them.
func TestStreamsRecordedExportedImported(t *testing.T) {
	w := recordingWorld(t, "rawnode")
	ctx := context.Background()
	pushTo(t, w, &pb.Entity{
		Id: "cam1", Label: proto.String("camera"),
		Video: &pb.VideoComponent{Codec: "avc1"},
	})

	aus, err := testvideo.Levels(64, 48, 12, 5)
	if err != nil {
		t.Fatal(err)
	}
	var freshes []time.Time
	for _, au := range aus {
		resp, err := w.Write(ctx, connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{{
			Id: "cam1", VideoFrame: &pb.VideoFrameComponent{Body: au.Data, Keyframe: proto.Bool(au.Keyframe)},
		}}}))
		if err != nil {
			t.Fatal(err)
		}
		freshes = append(freshes, resp.Msg.GetFresh()[0].AsTime())
		time.Sleep(5 * time.Millisecond)
	}
	// a detector found a person in frame 5
	frame := func(i int) *pb.Reference {
		return &pb.Reference{EntityId: "cam1", Component: pb.EntityComponent_EntityComponentVideoFrame.Enum(), From: timestamppb.New(freshes[i])}
	}
	pushTo(t, w, &pb.Entity{Id: "person1", Label: proto.String("person"), Detection: &pb.DetectionComponent{Frame: frame(5)}})
	joined := func(rfs []*pb.RecordedSample) string {
		var s []string
		for i, rf := range rfs {
			if len(rf.GetCiting()) > 0 {
				d := ""
				for _, e := range rf.GetCiting() {
					d += ":" + e.GetId()
				}
				s = append(s, fmt.Sprint(i)+d)
			}
		}
		return strings.Join(s, ",")
	}

	srv := httptest.NewServer(NewAPIMux(w, nil, nil, nil))
	defer srv.Close()
	hc := _goconnect.NewHistoryServiceClient(srv.Client(), srv.URL)

	var got []*pb.Entity
	deadline := time.Now().Add(5 * time.Second)
	for len(got) < 12 && time.Now().Before(deadline) {
		got = readRecorded(t, hc, "cam1", freshes[0], false)
		time.Sleep(20 * time.Millisecond)
	}
	if len(got) != 12 {
		t.Fatalf("read back %d frames, want 12", len(got))
	}
	for i, f := range got {
		if !f.GetLifetime().GetFresh().AsTime().Equal(freshes[i]) || !bytes.Equal(f.GetVideoFrame().GetBody(), aus[i].Data) {
			t.Fatalf("frame %d: %v", i, f)
		}
	}
	if got := joined(readJoined(t, hc, "cam1", freshes[0], false)); got != "5:person1" {
		t.Fatalf("cited frames %q, want 5 with its person", got)
	}
	// from frame 6, at the keyframe before it: 5
	if fr := readRecorded(t, hc, "cam1", freshes[6], true); len(fr) != 7 || !fr[0].GetLifetime().GetFresh().AsTime().Equal(freshes[5]) {
		t.Fatalf("keyframe read: %d frames", len(fr))
	}
	// the streams are kept with the world, in one budget
	if st := w.history.Stats(); st.Bytes == 0 {
		t.Fatalf("stats: %+v", st)
	}

	w2 := recordingWorld(t, "othernode")
	importHistoryTo(t, w2, exportHistoryOf(t, w))
	srv2 := httptest.NewServer(NewAPIMux(w2, nil, nil, nil))
	defer srv2.Close()
	hc2 := _goconnect.NewHistoryServiceClient(srv2.Client(), srv2.URL)
	// no live stream there: its detections are waited for the default
	// settle, so the newest frames come once that passed
	var fr []*pb.Entity
	for deadline := time.Now().Add(5 * time.Second); len(fr) < 12 && time.Now().Before(deadline); {
		fr = readRecorded(t, hc2, "cam1", freshes[0], false)
		time.Sleep(20 * time.Millisecond)
	}
	if len(fr) != 12 || !fr[11].GetLifetime().GetFresh().AsTime().Equal(freshes[11]) {
		t.Fatalf("imported: %d frames", len(fr))
	}
	if got := joined(readJoined(t, hc2, "cam1", freshes[0], false)); got != "5:person1" {
		t.Fatalf("imported, cited frames %q", got)
	}
}

// The options of an export come as a JSON body, or as the "options" field
// of a form a browser submits to download the pack itself.
func TestExportOptionsFromForm(t *testing.T) {
	note := `map tiles "missing" & more`
	opts, _ := json.Marshal(exportOpts{UserNote: note})
	for name, req := range map[string]*http.Request{
		"json": httptest.NewRequest(http.MethodPost, "/diagnostic/export", bytes.NewReader(opts)),
		"form": func() *http.Request {
			r := httptest.NewRequest(http.MethodPost, "/diagnostic/export",
				strings.NewReader(url.Values{"options": {string(opts)}}.Encode()))
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			return r
		}(),
	} {
		got, err := parseExportOpts(req)
		if err != nil || got.UserNote != note {
			t.Errorf("%s: note %q, err %v", name, got.UserNote, err)
		}
	}
}

// A recorded sample comes with when it happened (its entity's fresh) and
// when this node accepted it (the event's now): a camera's frame is
// accepted later than it was captured by how long it took to get here, and
// read on the accepted timeline, frames come by when they were accepted.
func TestReadStreamAccepted(t *testing.T) {
	w := recordingWorld(t, "acceptnode")
	ctx := context.Background()
	pushTo(t, w, &pb.Entity{Id: "cam2", Video: &pb.VideoComponent{Codec: "avc1"}})
	aus, err := testvideo.Levels(64, 48, 4, 4)
	if err != nil {
		t.Fatal(err)
	}
	const lag = 300 * time.Millisecond
	var freshes []time.Time
	for _, au := range aus {
		fresh := time.Now().Add(-lag) // captured lag ago
		freshes = append(freshes, fresh)
		if _, err := w.Write(ctx, connect.NewRequest(&pb.StreamWriteRequest{Values: []*pb.Entity{{
			Id: "cam2", Lifetime: &pb.Lifetime{Fresh: timestamppb.New(fresh)},
			VideoFrame: &pb.VideoFrameComponent{Body: au.Data, Keyframe: proto.Bool(au.Keyframe)},
		}}})); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	srv := httptest.NewServer(NewAPIMux(w, nil, nil, nil))
	defer srv.Close()
	hc := _goconnect.NewHistoryServiceClient(srv.Client(), srv.URL)

	read := func(tl pb.HistoryTimeline, from time.Time) []*pb.RecordedSample {
		var out []*pb.RecordedSample
		deadline := time.Now().Add(5 * time.Second)
		for len(out) < len(aus) && time.Now().Before(deadline) {
			out = nil
			s, err := hc.ReadStream(ctx, connect.NewRequest(&pb.HistoryReadStreamRequest{
				EntityId: "cam2", Component: pb.EntityComponent_EntityComponentVideoFrame, From: timestamppb.New(from), Timeline: tl,
			}))
			if err != nil {
				t.Fatal(err)
			}
			for s.Receive() {
				out = append(out, s.Msg().GetSamples()...)
			}
			time.Sleep(20 * time.Millisecond)
		}
		return out
	}

	got := read(pb.HistoryTimeline_HistoryTimelineFresh, freshes[0])
	if len(got) != len(aus) {
		t.Fatalf("read %d frames, want %d", len(got), len(aus))
	}
	for i, rf := range got {
		ev := rf.GetEvent()
		if !ev.GetEntity().GetLifetime().GetFresh().AsTime().Equal(freshes[i]) {
			t.Fatalf("frame %d fresh %v, want %v", i, ev.GetEntity().GetLifetime().GetFresh().AsTime(), freshes[i])
		}
		if !ev.GetNow().IsValid() {
			t.Fatalf("frame %d has no accepted time", i)
		}
		if d := ev.GetNow().AsTime().Sub(freshes[i]); d < lag || d > lag+time.Second {
			t.Errorf("frame %d accepted %v after it happened, want ~%v", i, d, lag)
		}
	}
	// on the accepted timeline, from when the first was accepted
	acc := read(pb.HistoryTimeline_HistoryTimelineAccepted, got[0].GetEvent().GetNow().AsTime())
	if len(acc) != len(aus) {
		t.Fatalf("accepted timeline: read %d frames, want %d", len(acc), len(aus))
	}
}
