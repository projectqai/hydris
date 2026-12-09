package view

import (
	"bytes"
	"strings"
	"testing"
)

const (
	evMarker = `<?xml version="1.0" encoding="UTF-8"?><event version="2.0" uid="m-1" type="a-h-G"><point lat="1" lon="2"/><detail/></event>`
	evSelf   = `<event version="2.0" uid="ANDROID-1" type="a-f-G-U-C"><point lat="1" lon="2"/><detail><takv platform="ATAK-CIV"/></detail></event>`
)

// ATAK sends its markers and its own position in one burst on connect: each
// must come out on its own, so the self report is not read as the marker's.
func TestCoTSplitterBurst(t *testing.T) {
	var s cotSplitter
	got := s.feed([]byte(evMarker + "\n" + evSelf + "\n"))
	if len(got) != 2 {
		t.Fatalf("%d events, want 2", len(got))
	}
	if isSelfReport(string(got[0])) || !isSelfReport(string(got[1])) {
		t.Fatal("self report not in the second event alone")
	}
	if !strings.Contains(string(got[0]), `uid="m-1"`) {
		t.Fatalf("first event = %s", got[0])
	}
}

func TestCoTSplitterAcrossReads(t *testing.T) {
	var s cotSplitter
	half := len(evSelf) / 2
	if got := s.feed([]byte(evSelf[:half])); len(got) != 0 {
		t.Fatalf("half an event gave %d", len(got))
	}
	got := s.feed([]byte(evSelf[half:] + evMarker[:10]))
	if len(got) != 1 || string(got[0]) != evSelf {
		t.Fatalf("got %q", got)
	}
	got = s.feed([]byte(evMarker[10:]))
	if len(got) != 1 || string(got[0]) != evMarker {
		t.Fatalf("got %q", got)
	}
}

// Events come out as copies: the reader reuses its buffer.
func TestCoTSplitterCopies(t *testing.T) {
	var s cotSplitter
	buf := []byte(evSelf)
	got := s.feed(buf)
	copy(buf, bytes.Repeat([]byte("x"), len(buf)))
	if string(got[0]) != evSelf {
		t.Fatal("event shares the read buffer")
	}
}

func TestCoTSplitterDropsEndlessGarbage(t *testing.T) {
	var s cotSplitter
	s.feed(bytes.Repeat([]byte("a"), maxPendingCoT+1))
	if len(s.pending) != 0 {
		t.Fatalf("held %d bytes of garbage", len(s.pending))
	}
	if got := s.feed([]byte(evSelf)); len(got) != 1 {
		t.Fatal("no event after garbage")
	}
}
