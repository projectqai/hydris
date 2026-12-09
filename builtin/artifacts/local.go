package artifacts

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// ErrInvalidID is returned for an artifact id that is empty or holds one of
// shellChars.
var ErrInvalidID = errors.New("artifact id is empty or holds a shell character")

// shellChars holds the characters that an id cannot hold because shells and
// browsers give them a meaning.
const shellChars = "'\"`$%*|"

// LocalStore stores artifact blobs as flat files on the local filesystem.
type LocalStore struct {
	dataDir string
}

// NewLocalStore creates a LocalStore, creating dataDir if needed. The files
// of an older store, which used the id as the file name, get their new names.
func NewLocalStore(dataDir string) (*LocalStore, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, fmt.Errorf("create artifact data dir: %w", err)
	}
	s := &LocalStore{dataDir: dataDir}
	s.renameOlderFiles()
	return s, nil
}

// Path returns the file of id in the store's directory.
func (s *LocalStore) Path(id string) (string, error) {
	name, err := fileName(id)
	if err != nil {
		return "", err
	}
	return filepath.Join(s.dataDir, name), nil
}

// maxFileName is the longest file name that usual file systems accept.
const maxFileName = 255

// fileName returns the name of the file that holds the blob of id. Two ids
// get two names, also where the file system ignores case (macOS, Windows)
// or changes a name (Windows). A name has no capital letter, no "." at its
// start or end, no "~" (Windows short names have one) and no character that
// a file system gives a meaning.
//
// Each capital letter becomes "!" and its small letter, as in the Go module
// cache. Each other character outside a-z, 0-9, "-", "_" and an inner "."
// becomes "%" and two hex digits. Thus most ids are their own file name. A
// name that is too long becomes "%h" and the SHA-256 of the id.
func fileName(id string) (string, error) {
	if id == "" || strings.ContainsAny(id, shellChars) {
		return "", fmt.Errorf("%w: %q", ErrInvalidID, id)
	}
	var b strings.Builder
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case 'a' <= c && c <= 'z', '0' <= c && c <= '9', c == '-', c == '_',
			c == '.' && i > 0 && i < len(id)-1:
			b.WriteByte(c)
		case 'A' <= c && c <= 'Z':
			b.WriteByte('!')
			b.WriteByte(c - 'A' + 'a')
		default:
			fmt.Fprintf(&b, "%%%02x", c)
		}
	}
	name := b.String()
	if len(name) > maxFileName {
		sum := sha256.Sum256([]byte(id))
		name = "%h" + hex.EncodeToString(sum[:])
	}
	return name, nil
}

// renameOlderFiles gives each file that an older store named with the id
// the name that fileName gives. An older store used artifact ids, which are
// entity ids and thus have no "!" or "%". A name that fileName changes gets
// one of them, so a second run renames nothing. The temporary files of
// uploads stay.
func (s *LocalStore) renameOlderFiles() {
	entries, err := os.ReadDir(s.dataDir)
	if err != nil {
		slog.Warn("artifact store: read dir", "dir", s.dataDir, "error", err)
		return
	}
	for _, e := range entries {
		id := e.Name()
		if !e.Type().IsRegular() || strings.ContainsAny(id, "!%") || strings.HasPrefix(id, ".upload-") {
			continue
		}
		name, err := fileName(id)
		if err != nil || name == id {
			continue
		}
		if err := os.Rename(filepath.Join(s.dataDir, id), filepath.Join(s.dataDir, name)); err != nil {
			slog.Warn("artifact store: rename file of older store", "file", id, "name", name, "error", err)
		}
	}
}

func (s *LocalStore) Get(_ context.Context, id string) (io.ReadCloser, error) {
	path, err := s.Path(id)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// Open returns the underlying file for the artifact. The returned *os.File
// implements io.ReaderAt and exposes Stat() for size lookup, which is needed
// by consumers like archive/zip that require random access.
func (s *LocalStore) Open(_ context.Context, id string) (*os.File, error) {
	path, err := s.Path(id)
	if err != nil {
		return nil, err
	}
	return os.Open(path)
}

func (s *LocalStore) Put(_ context.Context, id string, r io.Reader) error {
	path, err := s.Path(id)
	if err != nil {
		return err
	}
	if err := s.checkDiskSpace(); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(s.dataDir, ".upload-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()

	if _, err := io.Copy(tmp, r); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("write artifact: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("sync artifact: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close artifact: %w", err)
	}

	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("rename artifact: %w", err)
	}
	return nil
}

func (s *LocalStore) Delete(_ context.Context, id string) error {
	path, err := s.Path(id)
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if os.IsNotExist(err) {
		return nil
	}
	return err
}

func (s *LocalStore) Exists(_ context.Context, id string) (bool, error) {
	path, err := s.Path(id)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}
