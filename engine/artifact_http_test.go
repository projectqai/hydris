package engine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"github.com/projectqai/hydris/builtin/artifacts"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/grpc"
)

func TestHandleArtifactGet_RangeAndETag(t *testing.T) {
	store, err := artifacts.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	artifacts.Server = artifacts.NewArtifactServer(store, nil)
	t.Cleanup(func() { artifacts.Server = nil })

	body := []byte("0123456789")
	if err := store.Put(context.Background(), "e1", bytes.NewReader(body)); err != nil {
		t.Fatal(err)
	}

	sha := "deadbeef"
	w := testWorld(map[string]*pb.Entity{
		"e1": {Id: "e1", Artifact: &pb.ArtifactComponent{Id: "e1", ContentType: "audio/mpeg", Sha256: &sha}}, //nolint:staticcheck // SA1019
	})
	handler := handleArtifactGet(w)

	req := httptest.NewRequest("GET", "/artifacts/e1", nil)
	req.SetPathValue("id", "e1")
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != 206 {
		t.Fatalf("expected 206 Partial Content, got %d", rec.Code)
	}
	if got := rec.Body.String(); got != "0123" {
		t.Errorf("expected partial body %q, got %q", "0123", got)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "audio/mpeg" {
		t.Errorf("expected Content-Type audio/mpeg, got %q", ct)
	}
	etag := rec.Header().Get("ETag")
	if etag != `"deadbeef"` {
		t.Errorf("expected ETag %q, got %q", `"deadbeef"`, etag)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("expected Cache-Control no-cache, got %q", cc)
	}

	// Conditional GET with matching If-None-Match should short-circuit to 304.
	req2 := httptest.NewRequest("GET", "/artifacts/e1", nil)
	req2.SetPathValue("id", "e1")
	req2.Header.Set("If-None-Match", etag)
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)

	if rec2.Code != 304 {
		t.Fatalf("expected 304 Not Modified, got %d", rec2.Code)
	}
}

type remoteOnlyStore struct{ data map[string][]byte }

func (s *remoteOnlyStore) Get(_ context.Context, id string) (io.ReadCloser, error) {
	b, ok := s.data[id]
	if !ok {
		return nil, os.ErrNotExist
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (s *remoteOnlyStore) Put(context.Context, string, io.Reader) error { return errors.New("unused") }
func (s *remoteOnlyStore) Delete(context.Context, string) error         { return nil }
func (s *remoteOnlyStore) Exists(context.Context, string) (bool, error) { return false, nil }

func TestHandleArtifactGet_RemoteBackendFallsBackWithoutRange(t *testing.T) {
	local, err := artifacts.NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	artifacts.Server = artifacts.NewArtifactServer(local, nil)
	t.Cleanup(func() { artifacts.Server = nil })

	body := []byte("remote-bytes-not-on-disk")
	artifacts.Server.SetStore(&remoteOnlyStore{data: map[string][]byte{"e2": body}})

	sha := "cafef00d"
	w := testWorld(map[string]*pb.Entity{
		"e2": {Id: "e2", Artifact: &pb.ArtifactComponent{Id: "e2", ContentType: "application/octet-stream", Sha256: &sha}}, //nolint:staticcheck // SA1019
	})
	handler := handleArtifactGet(w)

	req := httptest.NewRequest("GET", "/artifacts/e2", nil)
	req.SetPathValue("id", "e2")
	req.Header.Set("Range", "bytes=0-3")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("expected 200 (no Range support for remote store), got %d", rec.Code)
	}
	if got := rec.Body.Bytes(); !bytes.Equal(got, body) {
		t.Errorf("expected body %q, got %q", body, got)
	}
	if etag := rec.Header().Get("ETag"); etag != `"cafef00d"` {
		t.Errorf("expected ETag %q, got %q", `"cafef00d"`, etag)
	}
}

// worldClient is the world as the artifact server calls it, served by w.
type worldClient struct {
	pb.WorldServiceClient
	w *WorldServer
}

func (c worldClient) GetEntity(ctx context.Context, in *pb.GetEntityRequest, _ ...grpc.CallOption) (*pb.GetEntityResponse, error) {
	resp, err := c.w.GetEntity(ctx, connect.NewRequest(in))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

func (c worldClient) Push(ctx context.Context, in *pb.EntityChangeRequest, _ ...grpc.CallOption) (*pb.EntityChangeResponse, error) {
	resp, err := c.w.Push(ctx, connect.NewRequest(in))
	if err != nil {
		return nil, err
	}
	return resp.Msg, nil
}

// An artifact id that leads out of the store reads and writes nothing there.
func TestArtifactIDStaysInStore(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := artifacts.NewLocalStore(filepath.Join(dir, "artifacts"))
	if err != nil {
		t.Fatal(err)
	}
	w := testWorld(nil)
	artifacts.Server = artifacts.NewArtifactServer(store, worldClient{w: w})
	t.Cleanup(func() { artifacts.Server = nil })
	w.initEntity(&pb.Entity{Id: "x", Artifact: &pb.ArtifactComponent{Id: "../outside"}}) //nolint:staticcheck // SA1019

	req := httptest.NewRequest(http.MethodGet, "/artifacts/x", nil)
	req.SetPathValue("id", "x")
	rec := httptest.NewRecorder()
	handleArtifactGet(w).ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("GET: status %d, body %q", rec.Code, rec.Body)
	}

	req = httptest.NewRequest(http.MethodPost, "/artifacts/x", strings.NewReader("written"))
	req.SetPathValue("id", "x")
	handleArtifactPost(nil).ServeHTTP(httptest.NewRecorder(), req)
	if b, err := os.ReadFile(outside); err != nil || string(b) != "secret" {
		t.Errorf("POST wrote outside the store: %q, %v", b, err)
	}
	rc, err := store.Get(context.Background(), "../outside")
	if err != nil {
		t.Fatalf("POST wrote nothing in the store: %v", err)
	}
	defer rc.Close()
	if b, _ := io.ReadAll(rc); string(b) != "written" {
		t.Errorf("store holds %q", b)
	}
}
