package history

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strconv"
	"sync"
	"testing"
	"time"
)

// recorded makes a node's history of n tracks and exports it.
func recorded(t *testing.T, prefix string, n int) []byte {
	t.Helper()
	w := startWorld(t, startNode(t), Options{})
	for i := range n {
		w.set(track(prefix+strconv.Itoa(i), float64(i)))
	}
	w.r.Flush()
	return exportMCAP(t, w.r)
}

// diskSize is what importing file takes on the disk.
func diskSize(t *testing.T, file []byte) uint64 {
	t.Helper()
	w := startWorld(t, startNode(t), Options{})
	st := importMCAP(t, w.r, false, file)
	w.r.mu.RLock()
	defer w.r.mu.RUnlock()
	for _, rec := range w.r.recs {
		if rec.id == st.Recording {
			return rec.bytes()
		}
	}
	t.Fatal("not imported")
	return 0
}

func heldIDs(r *Recorder) map[string]bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := map[string]bool{}
	for _, rec := range r.recs {
		if !rec.local {
			out[rec.id] = true
		}
	}
	return out
}

// Over budget, the import imported earliest goes first, not the one whose
// data is oldest; the import just made, and the local recording, never go.
func TestImportPushesOutEarliestImported(t *testing.T) {
	oldest := recorded(t, "c", 200) // its data is the oldest of the three
	time.Sleep(5 * time.Millisecond)
	a := recorded(t, "a", 200)
	b := recorded(t, "b", 200)

	n := startWorld(t, startNode(t), Options{})
	for i := range 20 {
		n.set(track("l"+strconv.Itoa(i), float64(i)))
	}
	n.r.Flush()

	d := max(diskSize(t, a), diskSize(t, b), diskSize(t, oldest))
	stA := importMCAP(t, n.r, false, a)
	stB := importMCAP(t, n.r, false, b)
	if got := heldIDs(n.r); !got[stA.Recording] || !got[stB.Recording] {
		t.Fatalf("both fit, held %v", got)
	}
	// room for what is held and half an import more: a third pushes one
	// out (and leaves room for the local recording to grow meanwhile)
	n.r.mu.RLock()
	var held uint64
	for _, rec := range n.r.recs {
		if !rec.local {
			held += rec.bytes()
		}
	}
	local := n.r.local.bytes()
	n.r.mu.RUnlock()
	limit := local + held + d/2
	if local < limit/10 {
		limit = (held + d/2) * 10 / 9
	}
	if err := n.r.SetLimit(strconv.FormatUint(limit, 10)); err != nil {
		t.Fatal(err)
	}
	if got := heldIDs(n.r); len(got) != 2 {
		t.Fatalf("the limit alone pushed out imports: held %v", got)
	}
	stC := importMCAP(t, n.r, false, oldest)
	got := heldIDs(n.r)
	if !got[stC.Recording] {
		t.Errorf("the import just made was deleted (its data is the oldest): held %v", got)
	}
	if got[stA.Recording] {
		t.Errorf("the earliest import stayed: held %v", got)
	}
	if !got[stB.Recording] {
		t.Errorf("the later import went: held %v", got)
	}
	if l := n.r.local.bytes(); l < local {
		t.Errorf("local recording trimmed by an import: %d < %d", l, local)
	}

	// the order survives a restart: recorded in recording.json
	n.r.mu.RLock()
	var order []string
	for _, rec := range n.r.recs {
		if !rec.local {
			order = append(order, rec.id)
		}
	}
	n.r.mu.RUnlock()
	if len(order) != 2 || order[0] != stB.Recording || order[1] != stC.Recording {
		t.Errorf("imports in order %v, want [%s %s]", order, stB.Recording, stC.Recording)
	}
}

// gated serves head, then waits for open before the rest.
type gated struct {
	head, rest []byte
	open       chan struct{}
	served     chan struct{}
	once       sync.Once
}

func (g *gated) Read(p []byte) (int, error) {
	if len(g.head) > 0 {
		n := copy(p, g.head)
		g.head = g.head[n:]
		return n, nil
	}
	g.once.Do(func() { close(g.served) })
	<-g.open
	if len(g.rest) == 0 {
		return 0, io.EOF
	}
	n := copy(p, g.rest)
	g.rest = g.rest[n:]
	return n, nil
}

// Two imports uploading at once cannot both take the same room.
func TestImportsAtOnceShareTheRoom(t *testing.T) {
	file := recorded(t, "t", 300)
	d := diskSize(t, file)
	n := startWorld(t, startNode(t), Options{})
	n.r.Flush()
	// room for 1.3 imports of it: one fits, and the
	// second does not beside what the first holds while it uploads
	limit := d*13/10 + n.r.local.bytes()
	if n.r.local.bytes() < limit/10 {
		limit = d * 13 / 10 * 10 / 9
	}
	if err := n.r.SetLimit(strconv.FormatUint(limit, 10)); err != nil {
		t.Fatal(err)
	}

	half := len(file) - 1
	g := &gated{head: file[:half], rest: file[half:], open: make(chan struct{}), served: make(chan struct{})}
	first := make(chan error, 1)
	go func() {
		_, err := n.r.Import(context.Background(), []io.Reader{g}, ImportOptions{})
		first <- err
	}()
	<-g.served // the first holds most of the file's size of the room

	_, err := n.r.Import(context.Background(), []io.Reader{bytes.NewReader(file)}, ImportOptions{})
	if !errors.Is(err, ErrOverBudget) {
		t.Errorf("the second import while the first uploads: %v, want over budget", err)
	}
	close(g.open)
	if err := <-first; err != nil {
		t.Fatalf("the first import: %v", err)
	}
	n.r.mu.RLock()
	reserved := n.r.reserved
	n.r.mu.RUnlock()
	if reserved != 0 {
		t.Errorf("%d bytes still held after both", reserved)
	}
	// what it holds now is its own: the room is free for a new one, which
	// pushes it out
	st := importMCAP(t, n.r, false, file)
	if got := heldIDs(n.r); !got[st.Recording] {
		t.Errorf("a later import: held %v", got)
	}
}
