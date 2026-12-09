package detector

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

var t0 = time.Unix(1700000000, 0)

func at(ms int) time.Time { return t0.Add(time.Duration(ms) * time.Millisecond) }

func box(label string, conf float32, x, y, w, h int) Box {
	return Box{Label: label, Confidence: conf, X: x, Y: y, Width: w, Height: h, FrameWidth: 1280, FrameHeight: 720}
}

func ids(ts []Tracked) []int {
	out := make([]int, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

func TestTracker(t *testing.T) {
	var tr Tracker
	step := func(ms int, boxes []Box, want ...int) {
		t.Helper()
		if got := ids(tr.Update(at(ms), boxes)); !slices.Equal(got, want) {
			t.Fatalf("at %dms: ids %v, want %v", ms, got, want)
		}
	}
	p := func(x int) Box { return box("person", 0.9, x, 100, 40, 100) }

	// two people walking, in whatever order the model ranks them
	step(0, []Box{p(0), p(300)}, 0, 1)
	step(100, []Box{p(305), p(5)}, 1, 0)
	step(200, []Box{p(10), p(310)}, 0, 1)
	// the model calls the second a car for a frame: it is still the
	// second, reported as what it was mostly called; a car elsewhere is
	// another object
	got := tr.Update(at(300), []Box{p(15), box("car", 0.9, 315, 100, 40, 100), box("car", 0.9, 900, 400, 120, 60)})
	if !slices.Equal(ids(got), []int{0, 1, 2}) || got[1].Box.Label != "person" {
		t.Fatalf("at 300ms: %+v", got)
	}
	// it is missed for a frame and comes back under its number
	step(400, []Box{p(20)}, 0)
	step(500, []Box{p(25), p(325)}, 0, 1)
	// it is gone for long: when something shows there again, it is new
	for ms := 600; ms <= 3000; ms += 100 {
		step(ms, []Box{p(25 + (ms-500)/20)}, 0)
	}
	step(3100, []Box{p(150), p(325)}, 0, 3)
}

// An unsure box alone is no object: it is reported once seen again. An
// unsure box keeps an object that was seen surely.
func TestTrackerConfirms(t *testing.T) {
	var tr Tracker
	unsure := func(x int) Box { return box("person", 0.45, x, 100, 40, 100) }
	if got := ids(tr.Update(at(0), []Box{unsure(100)})); got[0] != -1 {
		t.Fatalf("a box seen once, unsure, was reported: %v", got)
	}
	if got := ids(tr.Update(at(100), []Box{unsure(102)})); got[0] != 0 {
		t.Fatalf("seen twice, not reported: %v", got)
	}
	// a false positive in one frame never makes an entity, nor a drop
	tr.Update(at(200), []Box{unsure(104), box("dog", 0.5, 900, 500, 40, 40)})
	tr.Update(at(300), []Box{unsure(106)})
	if d := tr.Dropped(); len(d) != 0 {
		t.Fatalf("dropped %v", d)
	}
	// below trackNewConfidence a box only keeps an object alive
	var tr2 Tracker
	if got := ids(tr2.Update(at(0), []Box{box("person", 0.3, 0, 0, 40, 100)})); got[0] != -1 {
		t.Fatalf("an unsure box alone started an object: %v", got)
	}
	tr2.Update(at(0), nil)
	tr2.Update(at(100), []Box{box("person", 0.9, 500, 100, 40, 100)})
	if got := ids(tr2.Update(at(200), []Box{box("person", 0.3, 502, 100, 40, 100)})); got[0] != 0 {
		t.Fatalf("an unsure box of a known object: %v", got)
	}
}

// At a detector's few frames a second, a walking person moves more than
// their box between frames, and boxes jitter: overlap alone loses them,
// the prediction does not. The box reported is the one measured: it is
// drawn on its frame, and a smoothed one would trail the object.
func TestTrackerSparseAndNoisy(t *testing.T) {
	var tr Tracker
	rng := rand.New(rand.NewPCG(1, 2))
	jitter := func() int { return rng.IntN(9) - 4 }
	for i := range 20 {
		// 2 frames a second, 120 px a second: 60 px a frame, a box 50 wide
		b := box("person", 0.8, 100+60*i+jitter(), 200+jitter(), 50+jitter(), 120+jitter())
		got := tr.Update(at(500*i), []Box{b})
		if got[0].ID != 0 {
			t.Fatalf("frame %d: id %d", i, got[0].ID)
		}
		if got[0].Box != b {
			t.Fatalf("frame %d: reported %+v, measured %+v", i, got[0].Box, b)
		}
	}
}

// Two objects whose paths cross keep their numbers: the assignment takes
// where each is going into account.
func TestTrackerCrossing(t *testing.T) {
	var tr Tracker
	for i := range 12 {
		a := box("person", 0.9, 100+40*i, 200, 50, 120)
		b := box("person", 0.9, 540-40*i, 210, 50, 120)
		got := ids(tr.Update(at(200*i), []Box{a, b}))
		if !slices.Equal(got, []int{0, 1}) {
			t.Fatalf("step %d: %v", i, got)
		}
	}
}

// A model calls one object a tv in one frame and a laptop in the next:
// it stays one object, reported with the label it is mostly given.
func TestTrackerRelabel(t *testing.T) {
	var tr Tracker
	labels := []string{"tv", "tv", "laptop", "tv", "laptop", "tv"}
	for i, l := range labels {
		got := tr.Update(at(500*i), []Box{box(l, 0.8, 800, 300, 200, 150)})
		if got[0].ID != 0 || got[0].Box.Label != "tv" {
			t.Fatalf("frame %d (%s): %+v", i, l, got[0])
		}
	}
}

// An object missed for a while coasts where it was going, slower and
// slower, and comes back under its number; when it is gone it is dropped.
func TestTrackerCoasts(t *testing.T) {
	var tr Tracker
	for i := range 5 {
		tr.Update(at(500*i), []Box{box("car", 0.9, 100+80*i, 300, 120, 60)})
	}
	// three frames missed, then found a bit short of where it would be
	for i := 5; i < 8; i++ {
		tr.Update(at(500*i), nil)
	}
	if got := ids(tr.Update(at(4000), []Box{box("car", 0.9, 640, 300, 120, 60)})); got[0] != 0 {
		t.Fatalf("not found again: %v", got)
	}
	for i := 9; i < 20; i++ {
		tr.Update(at(500*i), nil)
	}
	if d := tr.Dropped(); !slices.Equal(d, []int{0}) {
		t.Fatalf("dropped %v", d)
	}
}

// An object that stands still, its box jittering as models' boxes do,
// stays one object.
func TestTrackerSteady(t *testing.T) {
	var tr Tracker
	rng := rand.New(rand.NewPCG(3, 4))
	jitter := func() int { return rng.IntN(13) - 6 }
	for i := range 30 {
		b := box("tv", 0.8, 800+jitter(), 300+jitter(), 200+jitter(), 150+jitter())
		if got := tr.Update(at(500*i), []Box{b}); got[0].ID != 0 {
			t.Fatalf("frame %d: id %d", i, got[0].ID)
		}
	}
}

// An object that stood still and starts to move stays the same object.
func TestTrackerStarts(t *testing.T) {
	var tr Tracker
	for i := range 10 {
		tr.Update(at(500*i), []Box{box("person", 0.9, 300, 200, 50, 120)})
	}
	for i := 10; i < 16; i++ {
		truth := 300 + 70*(i-9) // 140 px/s from rest
		got := tr.Update(at(500*i), []Box{box("person", 0.9, truth, 200, 50, 120)})
		if got[0].ID != 0 {
			t.Fatalf("frame %d: id %d", i, got[0].ID)
		}
	}
}

// A moving camera seen at 1 frame a second: every object shifts by more
// than its size between frames, the scene as a whole, and the model is
// unsure of them. They keep their numbers and are reported from their
// second frame on.
func TestTrackerMovingCameraSparse(t *testing.T) {
	var tr Tracker
	b := func(x, y int) Box { return box("building", 0.5, x, y, 80, 40) }
	scene := [][2]int{{100, 200}, {200, 230}, {150, 300}}
	shift := [2]int{120, -30} // per second
	var want []int
	for s := 0; s < 6; s++ {
		var boxes []Box
		for _, p := range scene {
			boxes = append(boxes, b(p[0]+s*shift[0], p[1]+s*shift[1]))
		}
		got := ids(tr.Update(at(s*1000), boxes))
		if s == 0 {
			continue // not sure enough to be reported on sight
		}
		if want == nil {
			want = got
		}
		if !slices.Equal(got, want) || slices.Contains(got, -1) {
			t.Fatalf("second %d: ids %v, want %v", s, got, want)
		}
	}
}
