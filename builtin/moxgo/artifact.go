package moxgo

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	pb "github.com/projectqai/proto/go"
)

// defaultManifest is assumed for an artifact that is a bare ONNX file, or
// an archive without manifest.json: an Ultralytics YOLO detection export,
// 640×640, COCO classes.
var defaultManifest = map[string]any{
	"inputs": map[string]any{
		"images": map[string]any{"type": "image", "width": 640, "height": 640},
	},
	"outputs": map[string]any{
		"output0": map[string]any{"type": "detection", "decoder": "yolo", "labels": "coco80"},
	},
}

// cacheDir is where artifact models are unpacked.
func cacheDir() string {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	return filepath.Join(base, "hydris", "moxgo", "models")
}

// fetchArtifactModel unpacks the model held by artifact entity id into a
// directory as moxgo lays out a pulled model (manifest.json, model.onnx,
// label files) and returns it with the blob's sha256. The blob is either
// such a directory as a zip, tar or tar.gz archive, or a bare ONNX file.
// Unpacked models are kept by sha256, so an unchanged artifact is not
// fetched again.
func fetchArtifactModel(ctx context.Context, world pb.WorldServiceClient, openBlob func(context.Context, string) (io.ReadCloser, error), cache, id string) (dir, sha string, err error) {
	resp, err := world.GetEntity(ctx, &pb.GetEntityRequest{Id: id})
	if err != nil {
		return "", "", fmt.Errorf("artifact %q: %w", id, err)
	}
	art := resp.GetEntity().GetArtifact()
	if art == nil {
		return "", "", fmt.Errorf("entity %q is not an artifact", id)
	}
	sha = art.GetSha256()
	key := safeName(id)
	if sha != "" {
		dir = filepath.Join(cache, key+"-"+sha[:min(16, len(sha))])
		if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
			return dir, sha, nil
		}
	}

	blobID := art.Id //nolint:staticcheck // SA1019: Artifact.Id migration pending, as the engine
	if blobID == "" {
		blobID = id
	}
	if openBlob == nil {
		return "", "", errors.New("artifact storage is not available")
	}
	rc, err := openBlob(ctx, blobID)
	if err != nil {
		return "", "", fmt.Errorf("artifact %q has no data here: %w", id, err)
	}
	defer func() { _ = rc.Close() }()

	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", "", err
	}
	tmp, err := os.MkdirTemp(cache, key+".tmp-")
	if err != nil {
		return "", "", err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	// spool to disk: zip needs to seek, and models are large
	blob := filepath.Join(tmp, "blob")
	f, err := os.Create(blob)
	if err != nil {
		return "", "", err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(f, h), rc)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", "", fmt.Errorf("artifact %q: read: %w", id, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if sha != "" && !strings.EqualFold(sha, got) {
		return "", "", fmt.Errorf("artifact %q: sha256 is %s, entity says %s", id, got, sha)
	}
	sha = got

	out := filepath.Join(tmp, "model")
	if err := unpackModel(blob, out); err != nil {
		return "", "", fmt.Errorf("artifact %q: %w", id, err)
	}
	dir = filepath.Join(cache, key+"-"+sha[:16])
	_ = os.RemoveAll(dir)
	if err := os.Rename(out, dir); err != nil {
		return "", "", err
	}
	return dir, sha, nil
}

// unpackModel turns blob into a model directory at out.
func unpackModel(blob, out string) error {
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	head := make([]byte, 512)
	f, err := os.Open(blob)
	if err != nil {
		return err
	}
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	_ = f.Close()

	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")):
		err = unzip(blob, out)
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		err = untar(blob, out, true)
	case len(head) >= 262 && string(head[257:262]) == "ustar":
		err = untar(blob, out, false)
	default:
		// a bare ONNX file
		err = os.Rename(blob, filepath.Join(out, "model.onnx"))
	}
	if err != nil {
		return err
	}
	return settleModelDir(out)
}

// settleModelDir moves an archive's single top-level folder up, checks
// there is a model, and writes the default manifest if there is none.
func settleModelDir(out string) error {
	if _, err := os.Stat(filepath.Join(out, "model.onnx")); os.IsNotExist(err) {
		entries, _ := os.ReadDir(out)
		if len(entries) == 1 && entries[0].IsDir() {
			sub := filepath.Join(out, entries[0].Name())
			inner, _ := os.ReadDir(sub)
			for _, e := range inner {
				if err := os.Rename(filepath.Join(sub, e.Name()), filepath.Join(out, e.Name())); err != nil {
					return err
				}
			}
			_ = os.Remove(sub)
		}
	}
	if _, err := os.Stat(filepath.Join(out, "model.onnx")); err != nil {
		// a single .onnx under another name will do
		matches, _ := filepath.Glob(filepath.Join(out, "*.onnx"))
		if len(matches) != 1 {
			return errors.New("no model.onnx in the archive")
		}
		if err := os.Rename(matches[0], filepath.Join(out, "model.onnx")); err != nil {
			return err
		}
	}
	if _, err := os.Stat(filepath.Join(out, "manifest.json")); os.IsNotExist(err) {
		data, _ := json.Marshal(defaultManifest)
		return os.WriteFile(filepath.Join(out, "manifest.json"), data, 0o644)
	}
	return nil
}

// target resolves an archive entry name under out, refusing any that would
// land outside it.
func target(out, name string) (string, error) {
	name = filepath.FromSlash(name)
	if filepath.IsAbs(name) || !filepath.IsLocal(name) {
		return "", fmt.Errorf("archive entry %q escapes the model directory", name)
	}
	return filepath.Join(out, name), nil
}

func writeFile(path string, r io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func unzip(blob, out string) error {
	zr, err := zip.OpenReader(blob)
	if err != nil {
		return err
	}
	defer func() { _ = zr.Close() }()
	for _, zf := range zr.File {
		if zf.FileInfo().IsDir() {
			continue
		}
		if !zf.Mode().IsRegular() {
			continue // no links
		}
		p, err := target(out, zf.Name)
		if err != nil {
			return err
		}
		rc, err := zf.Open()
		if err != nil {
			return err
		}
		err = writeFile(p, rc)
		_ = rc.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func untar(blob string, out string, gz bool) error {
	f, err := os.Open(blob)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var r io.Reader = bufio.NewReader(f)
	if gz {
		zr, err := gzip.NewReader(r)
		if err != nil {
			return err
		}
		defer func() { _ = zr.Close() }()
		r = zr
	}
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag != tar.TypeReg {
			continue // directories are made as needed; no links
		}
		p, err := target(out, hdr.Name)
		if err != nil {
			return err
		}
		if err := writeFile(p, tr); err != nil {
			return err
		}
	}
}

// safeName makes an entity id usable as a file name.
func safeName(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.Trim(b.String(), ".")
	if s == "" {
		s = "artifact"
	}
	return s
}
