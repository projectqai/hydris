package moxgo

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	_ "image/jpeg"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	gomaxv1 "github.com/aep/moxgo/pkg/proto/gomax/v1"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// TestEmbeddedArtifactModel runs a real model in-process, loaded from an
// artifact that is a bare YOLO ONNX file. Needs ONNX Runtime and
//
//	MOXGO_TEST_ONNX=path/to/yolo11n.onnx MOXGO_TEST_IMAGE=path/to/people.jpg
func TestEmbeddedArtifactModel(t *testing.T) {
	onnxPath, imgPath := os.Getenv("MOXGO_TEST_ONNX"), os.Getenv("MOXGO_TEST_IMAGE")
	if onnxPath == "" || imgPath == "" {
		t.Skip("set MOXGO_TEST_ONNX and MOXGO_TEST_IMAGE")
	}
	model, err := os.ReadFile(onnxPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(model)

	be := &embeddedBackend{embeddedConfig: embeddedConfig{
		logger: slog.Default(),
		world: fakeWorld{entities: map[string]*pb.Entity{
			"models.yolo": {Id: "models.yolo", Artifact: &pb.ArtifactComponent{Sha256: proto.String(hex.EncodeToString(sum[:]))}},
		}},
		openBlob: func(context.Context, string) (io.ReadCloser, error) { return os.Open(onnxPath) },
		cacheDir: t.TempDir(),
	}}
	defer be.close()

	ctx := context.Background()
	name, err := be.model(ctx, "artifact://models.yolo", "")
	if err != nil {
		t.Skipf("embedded moxgo unavailable: %v", err)
	}

	img, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatal(err)
	}

	// the image as JPEG, and as a video decoder would hand it out
	pic, _, err := image.Decode(bytes.NewReader(img))
	if err != nil {
		t.Fatal(err)
	}
	ycbcr, ok := pic.(*image.YCbCr)
	if !ok || ycbcr.SubsampleRatio != image.YCbCrSubsampleRatio420 {
		t.Skipf("MOXGO_TEST_IMAGE is not a 4:2:0 JPEG")
	}
	w, h := ycbcr.Rect.Dx(), ycbcr.Rect.Dy()
	planes := &pb.YCbCr420{}
	for y := 0; y < h; y++ {
		planes.Y = append(planes.Y, ycbcr.Y[y*ycbcr.YStride:y*ycbcr.YStride+w]...)
	}
	for y := 0; y < (h+1)/2; y++ {
		planes.Cb = append(planes.Cb, ycbcr.Cb[y*ycbcr.CStride:y*ycbcr.CStride+(w+1)/2]...)
		planes.Cr = append(planes.Cr, ycbcr.Cr[y*ycbcr.CStride:y*ycbcr.CStride+(w+1)/2]...)
	}
	for kind, frame := range map[string]*pb.GrabFrameResponse{
		"jpeg": {Picture: &pb.GrabFrameResponse_Jpeg{Jpeg: img}, Width: uint32(w), Height: uint32(h)},            //nolint:gosec // image size
		"raw":  {Picture: &pb.GrabFrameResponse_Ycbcr420{Ycbcr420: planes}, Width: uint32(w), Height: uint32(h)}, //nolint:gosec // image size
	} {
		start := time.Now()
		dets, ms, err := be.detect(ctx, name, nil, frame)
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		persons := 0
		for _, d := range dets {
			if d.Label == "person" && d.Confidence > 0.4 {
				persons++
			}
		}
		t.Logf("%s: %d detections, %d persons, inference %.1fms, call %v", kind, len(dets), persons, ms, time.Since(start))
		if persons == 0 {
			t.Fatalf("%s: no person found: %+v", kind, dets)
		}
	}

	// reloading an unchanged artifact keeps the loaded model
	if again, err := be.model(ctx, "artifact://models.yolo", ""); err != nil || again != name {
		t.Fatalf("reload: %v %v", again, err)
	}
}

func TestFromOutputs(t *testing.T) {
	dets, ms, err := fromOutputs("m", []*gomaxv1.OutputResult{
		{Name: "raw", Result: &gomaxv1.OutputResult_Raw{Raw: &gomaxv1.RawTensor{}}},
		{Name: "output0", Result: &gomaxv1.OutputResult_Detections{Detections: &gomaxv1.Detections{Items: []*gomaxv1.Detection{
			{Label: "boat", ClassId: 8, Confidence: 0.7, X1: 1, Y1: 2, X2: 3, Y2: 4},
		}}}},
	}, 9)
	if err != nil || ms != 9 || len(dets) != 1 || dets[0] != (detection{Label: "boat", ClassID: 8, Confidence: 0.7, X1: 1, Y1: 2, X2: 3, Y2: 4}) {
		t.Fatalf("%+v %v %v", dets, ms, err)
	}
	if _, _, err := fromOutputs("m", nil, 0); err == nil {
		t.Fatal("want error without detection output")
	}
}
