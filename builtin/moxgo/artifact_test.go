package moxgo

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

func zipOf(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tgzOf(t *testing.T, files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte(body))
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func unpack(t *testing.T, blob []byte) (string, error) {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, "blob")
	if err := os.WriteFile(p, blob, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "model")
	return out, unpackModel(p, out)
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestUnpackModel(t *testing.T) {
	manifest := `{"inputs":{"pixel_values":{"type":"image","width":704,"height":704}}}`

	t.Run("zip", func(t *testing.T) {
		out, err := unpack(t, zipOf(t, map[string]string{"manifest.json": manifest, "model.onnx": "onnx", "labels.names": "a\nb\n"}))
		if err != nil {
			t.Fatal(err)
		}
		if readFile(t, filepath.Join(out, "manifest.json")) != manifest || readFile(t, filepath.Join(out, "labels.names")) != "a\nb\n" {
			t.Fatal("zip not unpacked as is")
		}
	})

	t.Run("tar.gz with a top folder and another onnx name", func(t *testing.T) {
		out, err := unpack(t, tgzOf(t, map[string]string{"mymodel/manifest.json": manifest, "mymodel/best.onnx": "onnx"}))
		if err != nil {
			t.Fatal(err)
		}
		if readFile(t, filepath.Join(out, "model.onnx")) != "onnx" || readFile(t, filepath.Join(out, "manifest.json")) != manifest {
			t.Fatal("folder not moved up")
		}
	})

	t.Run("bare onnx gets the default manifest", func(t *testing.T) {
		out, err := unpack(t, []byte("\x08\x07onnx protobuf"))
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(out, "manifest.json"))), &m); err != nil || m["inputs"] == nil {
			t.Fatalf("manifest: %v %v", m, err)
		}
		if readFile(t, filepath.Join(out, "model.onnx")) != "\x08\x07onnx protobuf" {
			t.Fatal("model not kept")
		}
	})

	t.Run("escaping entry", func(t *testing.T) {
		if _, err := unpack(t, zipOf(t, map[string]string{"../evil": "x", "model.onnx": "onnx"})); err == nil {
			t.Fatal("want error for ../ entry")
		}
	})

	t.Run("archive without model", func(t *testing.T) {
		if _, err := unpack(t, zipOf(t, map[string]string{"readme.txt": "x"})); err == nil {
			t.Fatal("want error without onnx")
		}
	})
}

// fakeWorld answers GetEntity from a map.
type fakeWorld struct {
	pb.WorldServiceClient
	entities map[string]*pb.Entity
}

func (w fakeWorld) GetEntity(_ context.Context, in *pb.GetEntityRequest, _ ...grpc.CallOption) (*pb.GetEntityResponse, error) {
	e, ok := w.entities[in.Id]
	if !ok {
		return nil, os.ErrNotExist
	}
	return &pb.GetEntityResponse{Entity: e}, nil
}

func TestFetchArtifactModel(t *testing.T) {
	blob := zipOf(t, map[string]string{"model.onnx": "onnx"})
	sum := sha256.Sum256(blob)
	sha := hex.EncodeToString(sum[:])
	world := fakeWorld{entities: map[string]*pb.Entity{
		"models/boats": {Id: "models/boats", Artifact: &pb.ArtifactComponent{Sha256: proto.String(sha)}},
		"bad":          {Id: "bad", Artifact: &pb.ArtifactComponent{Sha256: proto.String("00")}},
		"plain":        {Id: "plain"},
	}}
	opens := 0
	open := func(_ context.Context, id string) (io.ReadCloser, error) {
		opens++
		return io.NopCloser(bytes.NewReader(blob)), nil
	}
	cache := t.TempDir()

	dir, got, err := fetchArtifactModel(context.Background(), world, open, cache, "models/boats")
	if err != nil || got != sha {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(dir) != cache {
		t.Fatalf("unpacked outside the cache: %s", dir)
	}
	// unchanged: from the cache
	if dir2, _, err := fetchArtifactModel(context.Background(), world, open, cache, "models/boats"); err != nil || dir2 != dir || opens != 1 {
		t.Fatalf("not cached: %v %d", err, opens)
	}
	if _, _, err := fetchArtifactModel(context.Background(), world, open, cache, "bad"); err == nil {
		t.Fatal("want sha256 mismatch")
	}
	if _, _, err := fetchArtifactModel(context.Background(), world, open, cache, "plain"); err == nil {
		t.Fatal("want error for a non-artifact")
	}
	entries, _ := os.ReadDir(cache)
	if len(entries) != 1 {
		t.Fatalf("temp dirs left in the cache: %v", entries)
	}
}
