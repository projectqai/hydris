package artifacts

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFileName(t *testing.T) {
	for id, want := range map[string]string{
		// ids as the CLI, the UI and the builtins make them
		"e1":                  "e1",
		"mission.import.1733": "mission.import.1733",
		"tileset.1733.0":      "tileset.1733.0",
		"maplayer-ab12":       "maplayer-ab12",
		"plugins.loraseal":    "plugins.loraseal",
		"artifact:1733":       "artifact%3a1733",

		"My.Plugin":    "!my.!plugin",
		"my.plugin.":   "my.plugin%2e",
		"myplug~1.blo": "myplug%7e1.blo",
		"user@host":    "user%40host",
		"a!b":          "a%21b",
		".":            "%2e",
		"..":           "%2e%2e",
		"..e1":         "%2e.e1",
		"../outside":   "%2e.%2foutside",
		`..\outside`:   "%2e.%5coutside",
	} {
		if got, err := fileName(id); err != nil || got != want {
			t.Errorf("fileName(%q) = %q, %v; want %q", id, got, err, want)
		}
	}
	if _, err := fileName(""); !errors.Is(err, ErrInvalidID) {
		t.Errorf("fileName(\"\"): %v", err)
	}
	long, err := fileName(strings.Repeat("A", 200))
	if err != nil || !strings.HasPrefix(long, "%h") || len(long) != 2+64 {
		t.Errorf("long id: %q, %v", long, err)
	}
}

// Ids that a file system that ignores case or changes names (macOS,
// Windows) would put in one file get names that stay apart, and every name
// is a usual file name.
func TestFileNamesStayApart(t *testing.T) {
	ids := []string{
		"my.plugin", "My.Plugin", "MY.PLUGIN", "my.plugin.", "my.plugin..",
		"MYPLUG~1", "myplug~1", "!my.!plugin",
		"artifact", "artifact:1", ".", "..", "...", "a", "A",
		strings.Repeat("a", 255), strings.Repeat("a", 256),
		strings.Repeat("A", 300), strings.Repeat("a", 300),
	}
	seen := map[string]string{}
	for _, id := range ids {
		name, err := fileName(id)
		if err != nil {
			t.Fatalf("fileName(%q): %v", id, err)
		}
		if len(name) > maxFileName || strings.HasPrefix(name, ".") || strings.HasSuffix(name, ".") ||
			strings.IndexFunc(name, func(r rune) bool { return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyz0123456789-_.!%", r) }) >= 0 {
			t.Errorf("fileName(%q) = %q is not a usual file name", id, name)
		}
		if other, ok := seen[strings.ToLower(name)]; ok {
			t.Errorf("%q and %q share the file %q", id, other, name)
		}
		seen[strings.ToLower(name)] = id
	}
}

// Every id that the store accepts names a file in its own directory, and an
// empty id names none.
func TestLocalStoreKeepsFilesInside(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(dir, "store")
	s, err := NewLocalStore(storeDir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	if _, err := s.Get(ctx, ""); !errors.Is(err, ErrInvalidID) {
		t.Errorf("Get: %v", err)
	}
	if _, err := s.Open(ctx, ""); !errors.Is(err, ErrInvalidID) {
		t.Errorf("Open: %v", err)
	}
	if err := s.Put(ctx, "", strings.NewReader("x")); !errors.Is(err, ErrInvalidID) {
		t.Errorf("Put: %v", err)
	}
	if err := s.Delete(ctx, ""); !errors.Is(err, ErrInvalidID) {
		t.Errorf("Delete: %v", err)
	}
	if ok, err := s.Exists(ctx, ""); ok || !errors.Is(err, ErrInvalidID) {
		t.Errorf("Exists: %v, %v", ok, err)
	}

	ids := []string{
		".", "..", "../outside", "a/../../outside", outside, `..\outside`, "a/b",
		"My.Plugin", "my.plugin", "artifact:1733", "e1", "..e1", strings.Repeat("x", 300),
	}
	for _, id := range ids {
		if err := s.Put(ctx, id, strings.NewReader(id)); err != nil {
			t.Fatalf("Put(%q): %v", id, err)
		}
	}
	for _, id := range ids {
		rc, err := s.Get(ctx, id)
		if err != nil {
			t.Fatalf("Get(%q): %v", id, err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		if string(b) != id {
			t.Errorf("Get(%q) = %q", id, b)
		}
	}
	if b, err := os.ReadFile(outside); err != nil || string(b) != "keep" {
		t.Errorf("file outside the store: %q, %v", b, err)
	}
	if entries, err := os.ReadDir(storeDir); err != nil || len(entries) != len(ids) {
		t.Errorf("store holds %d entries, %v; want %d files", len(entries), err, len(ids))
	}
	for _, id := range ids {
		if err := s.Delete(ctx, id); err != nil {
			t.Errorf("Delete(%q): %v", id, err)
		}
		if ok, err := s.Exists(ctx, id); ok || err != nil {
			t.Errorf("Exists(%q) after Delete: %v, %v", id, ok, err)
		}
	}
}

// A store gives the files that an older store named with the id their new
// names, once.
func TestLocalStoreRenamesOlderFiles(t *testing.T) {
	dir := t.TempDir()
	older := map[string]string{"plain.id": "1", "My.Plugin": "2", "artifact:1733": "3", "my.plugin.": "4"}
	for id, data := range older {
		if err := os.WriteFile(filepath.Join(dir, id), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".upload-1.tmp"), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := []string{"!my.!plugin", ".upload-1.tmp", "artifact%3a1733", "my.plugin%2e", "plain.id"}
	for range 2 {
		s, err := NewLocalStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		for id, data := range older {
			rc, err := s.Get(context.Background(), id)
			if err != nil {
				t.Fatalf("Get(%q): %v", id, err)
			}
			b, _ := io.ReadAll(rc)
			_ = rc.Close()
			if string(b) != data {
				t.Errorf("Get(%q) = %q, want %q", id, b, data)
			}
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		if !slices.Equal(names, want) {
			t.Errorf("files %q, want %q", names, want)
		}
	}
}

// The store refuses an id with a quote, "$", "%", "*" or "|".
func TestLocalStoreRefusesShellCharacters(t *testing.T) {
	s, err := NewLocalStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range "'\"`$%*|" {
		id := "a" + string(c) + "b"
		if _, err := s.Path(id); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Path(%q): %v", id, err)
		}
		if err := s.Put(context.Background(), id, strings.NewReader("x")); !errors.Is(err, ErrInvalidID) {
			t.Errorf("Put(%q): %v", id, err)
		}
	}
}
