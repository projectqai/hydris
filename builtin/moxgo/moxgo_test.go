package moxgo

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/projectqai/hydris/pkg/detector"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/types/known/structpb"
)

func testJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), uint8(x ^ y), 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestClientDetect(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/gomax.v1.InferenceService/Predict" || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		var req predictRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model == "missing" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"not_found","message":"model not found"}`))
			return
		}
		if !bytes.Equal(req.Inputs[0].FileBytes, []byte("img")) {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"inferenceTimeMs":12.5,"outputs":[{"name":"output0","shape":["1","84","8400"],
			"detections":{"items":[{"label":"person","classId":0,"confidence":0.9,"x1":1,"y1":2,"x2":30,"y2":40},{"label":"car","classId":2,"confidence":0.2,"x1":5,"y1":5,"x2":6,"y2":6}]}}]}`))
	}))
	defer srv.Close()
	c := newClient(srv.URL)

	dets, ms, err := c.detect(context.Background(), "yolo11n", nil, []byte("img"))
	if err != nil {
		t.Fatal(err)
	}
	if ms != 12.5 || len(dets) != 2 || dets[0].Label != "person" || dets[0].X2 != 30 {
		t.Fatalf("got %v %+v", ms, dets)
	}
	if _, _, err := c.detect(context.Background(), "missing", nil, []byte("img")); err == nil || err.Error() != "moxgo: not_found: model not found" {
		t.Fatalf("want connect error, got %v", err)
	}
}

func TestParseConfig(t *testing.T) {
	v, _ := structpb.NewStruct(map[string]any{"camera": " cam1 ", "stream": 2, "fps": 5, "min_confidence": 0, "labels": "Person, car,", "tracking": false})
	c, err := parseConfig(&pb.Entity{Config: &pb.ConfigurationComponent{Value: v}})
	if err != nil {
		t.Fatal(err)
	}
	if c.Camera != "cam1" || c.Model != defaultModel || c.Stream == nil || *c.Stream != 2 ||
		c.FPS != 5 || c.MinConfidence != 0 || !c.Labels["person"] || !c.Labels["car"] || len(c.Labels) != 2 || c.Tracking ||
		strings.Join(c.Prompts, ",") != "person,car" {
		t.Fatalf("got %+v", c)
	}
	// everything optional: no camera means pick one
	c, err = parseConfig(&pb.Entity{})
	if err != nil || c.Camera != "" || c.Stream != nil || c.FPS != defaultFPS || c.MinConfidence != defaultMinConfidence || !c.Tracking {
		t.Fatalf("defaults: %+v %v", c, err)
	}
}

func TestClaimsPick(t *testing.T) {
	cam := func(id string, published bool) *pb.Entity {
		e := &pb.Entity{Id: id, Camera: &pb.CameraComponent{}}
		if published {
			e.Camera.Streams = []*pb.MediaStream{{Protocol: pb.MediaStreamProtocol_MediaStreamProtocolMjpeg}}
		}
		return e
	}
	cams := []*pb.Entity{cam("d", true), cam("a", false), cam("c", true), cam("b", true)}
	ok := func(e *pb.Entity) bool { _, err := detector.PickStream(e, nil); return err == nil }
	c := &claims{byCamera: map[string]string{}}

	if err := c.claim("b", "p0"); err != nil {
		t.Fatal(err)
	}
	if err := c.claim("b", "p9"); err == nil {
		t.Fatal("want error claiming a taken camera")
	}
	// a: no stream, b: taken, c: configured for another pipeline
	got, err := c.pick("p1", cams, map[string]bool{"c": true}, ok)
	if err != nil || got.GetId() != "d" {
		t.Fatalf("pick: %v %v", got.GetId(), err)
	}
	if _, err := c.pick("p2", cams, map[string]bool{"c": true}, ok); err == nil {
		t.Fatal("want error when every camera is taken")
	}
	c.release("d", "p1")
	if got, err := c.pick("p2", cams, nil, ok); err != nil || got.GetId() != "c" {
		t.Fatalf("pick after release: %v %v", got.GetId(), err)
	}
}

func TestServiceSchemaOffersEmbeddedOnlyWhenAvailable(t *testing.T) {
	modes := func(embedded bool) []any {
		return serviceSchema(embedded).AsMap()["properties"].(map[string]any)["mode"].(map[string]any)["enum"].([]any)
	}
	if got := modes(true); len(got) != 2 || got[0] != modeEmbedded {
		t.Fatalf("with embedded: %v", got)
	}
	if got := modes(false); len(got) != 1 || got[0] != modeServer {
		t.Fatalf("without embedded: %v", got)
	}
	if _, ok := serviceSchema(false).AsMap()["properties"].(map[string]any)["library"]; ok {
		t.Fatal("library offered without embedded")
	}
}
