package detector

import (
	"math"
	"sort"
	"time"
)

// Tracker follows the boxes of one camera from frame to frame and gives
// each object a number that stays with it while it is seen, so that its
// detection entity is the same from frame to frame. A model finds boxes in
// each image on its own; the tracker says which box of a frame is which
// box of the frames before:
//
//   - Each object is expected where it was, moved on by its velocity (from
//     its last boxes, smoothed) and by the camera: a moving camera moves
//     the whole picture, often by more than an object's size between
//     frames analyzed a second apart, so the shift most objects agree on is
//     taken off first (sceneShift).
//   - A box is an object when its center is within a box diagonal of where
//     the object is expected and its size is similar. Its label must be the
//     same, unless it is very near: models call the same object a tv in one
//     frame and a laptop in the next. The nearest pairs are taken first.
//   - A box no object takes starts a new one when it is sure enough. An
//     object is reported once it was seen twice, or once surely.
//   - An object not seen is kept for a while, and dropped when it was
//     missed for long (Dropped); one not reported yet at once.
//
// Boxes come out as the model found them, with the label the object's
// boxes voted for, weighed by confidence. Not safe for concurrent use.
type Tracker struct {
	next    int
	tracks  []*track
	dropped []int
}

// Tracked is a box of a frame as tracked: the object's number (-1: not
// confirmed yet, not to be reported), and its box.
type Tracked struct {
	ID  int
	Box Box
}

type track struct {
	id        int
	confirmed bool
	hits      int
	cx, cy    float64 // center of its last box, px
	w, h      float64 // size of its last box, px
	vx, vy    float64 // px/s
	seen      time.Time
	missed    int // frames since
	votes     map[string]float64

	px, py float64 // where it is expected in the frame being matched
}

const (
	// a box starts an object when at least this sure; an object is
	// reported at once when its box is this sure, else from its second
	trackNewConfidence  = 0.4
	trackSureConfidence = 0.7
	// a box can be an object within this many of its box diagonals from
	// where it is expected, of another label within trackRelabel
	trackGate    = 1.0
	trackRelabel = 0.5
	// a box and an object differ in width and height by at most this factor
	trackSizeRatio = 2.5
	// an object is expected at most this far ahead on its velocity: one
	// missed for long is not predicted ever farther away
	trackPredictMax = time.Second
	// trackSmoothing is how much a new measurement moves the velocity
	trackSmoothing = 0.5
	// an object not seen is dropped when it was missed in at least
	// trackMissFrames frames and for longer than trackKeep
	trackMissFrames = 3
	trackKeep       = 2 * time.Second
)

// Update matches the boxes of a frame captured at the given time to the
// objects, and returns each box as tracked, in the order of boxes. Frames
// come in the order they were captured.
func (t *Tracker) Update(captured time.Time, boxes []Box) []Tracked {
	for _, tr := range t.tracks {
		dt := min(captured.Sub(tr.seen), trackPredictMax).Seconds()
		tr.px, tr.py = tr.cx+tr.vx*dt, tr.cy+tr.vy*dt
	}
	if dx, dy, ok := t.sceneShift(boxes); ok {
		for _, tr := range t.tracks {
			tr.px, tr.py = tr.px+dx, tr.py+dy
			tr.cx, tr.cy = tr.cx+dx, tr.cy+dy // so its velocity stays its own
		}
	}

	// the nearest pairs first
	type pair struct {
		track, box int
		cost       float64
	}
	var pairs []pair
	for i, tr := range t.tracks {
		for j, b := range boxes {
			if c, ok := tr.cost(b); ok {
				pairs = append(pairs, pair{i, j, c})
			}
		}
	}
	sort.SliceStable(pairs, func(a, b int) bool { return pairs[a].cost < pairs[b].cost })
	out := make([]Tracked, len(boxes))
	for i := range out {
		out[i].ID = -1
	}
	matchedT := make([]bool, len(t.tracks))
	matchedB := make([]bool, len(boxes))
	for _, p := range pairs {
		if matchedT[p.track] || matchedB[p.box] {
			continue
		}
		matchedT[p.track], matchedB[p.box] = true, true
		tr := t.tracks[p.track]
		tr.update(captured, boxes[p.box])
		if tr.confirmed {
			out[p.box] = Tracked{ID: tr.id, Box: tr.box(boxes[p.box])}
		}
	}

	kept := t.tracks[:0]
	for i, tr := range t.tracks {
		if !matchedT[i] {
			tr.missed++
			if !tr.confirmed {
				continue
			}
			if tr.missed >= trackMissFrames && captured.Sub(tr.seen) > trackKeep {
				t.dropped = append(t.dropped, tr.id)
				continue
			}
		}
		kept = append(kept, tr)
	}
	t.tracks = kept

	for j, b := range boxes {
		if matchedB[j] || b.Confidence < trackNewConfidence {
			continue
		}
		tr := newTrack(t.next, captured, b)
		t.next++
		t.tracks = append(t.tracks, tr)
		if tr.confirmed {
			out[j] = Tracked{ID: tr.id, Box: tr.box(b)}
		}
	}
	return out
}

// Dropped returns the numbers of the reported objects dropped since it was
// last called: objects gone.
func (t *Tracker) Dropped() []int {
	d := t.dropped
	t.dropped = nil
	return d
}

// sceneShift estimates how far the camera moved the whole picture: of the
// displacements from where an object is expected to a box it could be,
// the one most objects agree on, within half their box diagonal; a tie
// goes to the shorter. ok false unless at least two objects agree, and on
// more than on no shift at all.
func (t *Tracker) sceneShift(boxes []Box) (dx, dy float64, ok bool) {
	type move struct {
		track  int
		dx, dy float64
	}
	var moves []move
	for i, tr := range t.tracks {
		for _, b := range boxes {
			if tr.alike(b) {
				cx, cy, _, _ := center(b)
				moves = append(moves, move{i, cx - tr.px, cy - tr.py})
			}
		}
	}
	agree := func(x, y float64) int {
		n, last := 0, -1
		for _, m := range moves { // moves of a track are together
			if m.track != last && math.Hypot(m.dx-x, m.dy-y) <= 0.5*t.tracks[m.track].diagonal() {
				n, last = n+1, m.track
			}
		}
		return n
	}
	best, bestN := move{}, 0
	for _, m := range moves {
		n := agree(m.dx, m.dy)
		if n > bestN || (n == bestN && math.Hypot(m.dx, m.dy) < math.Hypot(best.dx, best.dy)) {
			best, bestN = m, n
		}
	}
	if bestN < 2 || agree(0, 0) >= bestN {
		return 0, 0, false
	}
	return best.dx, best.dy, true
}

func newTrack(id int, captured time.Time, b Box) *track {
	cx, cy, w, h := center(b)
	return &track{
		id: id, hits: 1, seen: captured,
		confirmed: b.Confidence >= trackSureConfidence,
		cx:        cx, cy: cy, w: w, h: h,
		votes: map[string]float64{b.Label: float64(b.Confidence)},
	}
}

func (tr *track) diagonal() float64 { return math.Hypot(max(tr.w, 1), max(tr.h, 1)) }

// alike: b's size is near the object's, and its label one the object was
// given.
func (tr *track) alike(b Box) bool {
	_, _, w, h := center(b)
	if r := w / max(tr.w, 1); r > trackSizeRatio || r < 1/trackSizeRatio {
		return false
	}
	if r := h / max(tr.h, 1); r > trackSizeRatio || r < 1/trackSizeRatio {
		return false
	}
	_, voted := tr.votes[b.Label]
	return voted
}

// cost of b being this object, in its box diagonals from where it is
// expected; ok false when it cannot be.
func (tr *track) cost(b Box) (float64, bool) {
	cx, cy, w, h := center(b)
	if r := w / max(tr.w, 1); r > trackSizeRatio || r < 1/trackSizeRatio {
		return 0, false
	}
	if r := h / max(tr.h, 1); r > trackSizeRatio || r < 1/trackSizeRatio {
		return 0, false
	}
	d := math.Hypot(cx-tr.px, cy-tr.py) / tr.diagonal()
	if b.Label != tr.label() {
		if d > trackRelabel {
			return 0, false
		}
		return d + trackRelabel, true
	}
	return d, d <= trackGate
}

// update moves the object to its box b in a frame captured then.
func (tr *track) update(captured time.Time, b Box) {
	cx, cy, w, h := center(b)
	if dt := captured.Sub(tr.seen).Seconds(); dt > 0 {
		vx, vy := (cx-tr.cx)/dt, (cy-tr.cy)/dt
		if tr.hits == 1 {
			tr.vx, tr.vy = vx, vy
		} else {
			tr.vx += trackSmoothing * (vx - tr.vx)
			tr.vy += trackSmoothing * (vy - tr.vy)
		}
	}
	tr.cx, tr.cy, tr.w, tr.h = cx, cy, w, h
	tr.seen = captured
	tr.missed = 0
	tr.hits++
	tr.votes[b.Label] += float64(b.Confidence)
	if tr.hits >= 2 || b.Confidence >= trackSureConfidence {
		tr.confirmed = true
	}
}

// label is the one the object's boxes voted for, weighed by confidence.
func (tr *track) label() string {
	best, n := "", -1.0
	for l, v := range tr.votes {
		if v > n || (v == n && l < best) {
			best, n = l, v
		}
	}
	return best
}

// box is b, the box the model found in the frame, with the label the
// object's boxes voted for: the model's box is where the object is in its
// frame.
func (tr *track) box(b Box) Box {
	b.Label = tr.label()
	return b
}

func center(b Box) (cx, cy, w, h float64) {
	w, h = float64(b.Width), float64(b.Height)
	return float64(b.X) + w/2, float64(b.Y) + h/2, w, h
}
