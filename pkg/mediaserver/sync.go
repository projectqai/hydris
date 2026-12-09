package mediaserver

import (
	"context"
	"go.opentelemetry.io/otel/attribute"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pb "github.com/projectqai/proto/go"
)

// A synced subscription shows each frame with the detections made from
// that frame. Each detection names its frame (DetectionComponent.frame:
// entity, component and from = the sample's fresh); a frame some detection
// names is analyzed. How long after a sample the detections citing it
// arrive is measured by the engine (StreamComponent latency_ms). Detectors
// analyze only some frames; each frame is shown with the detections of the
// analyzed frame nearest to it, before or after, so that a box is off by
// at most half the time between analyzed frames rather than a whole one.
// A frame's detections stand for later frames only until the next analyzed
// frame's result is due (stands): a frame after that with no analyzed frame near
// it is shown with none, so a box does not stay once its object is gone
// and the detector stopped reporting it. A stream is analyzed while
// detections name its frames, or while a detector takes its frames
// (Conn.Analyzing), finding something or not.
// The session plays each frame later than its fresh by the stream's
// latency plus half that time, so that the detections of the analyzed
// frame after a frame are there when it plays.

// syncStale: a stream whose last analyzed frame is older than this is
// taken to be no longer analyzed, and the video goes back to live. A
// variable so that tests need not wait it out.
var syncStale = func() *atomic.Int64 {
	var d atomic.Int64
	d.Store(int64(10 * time.Second))
	return &d
}()

const (
	// syncHistory is how far back detections are kept per frame
	syncHistory = 30 * time.Second
	// maxSyncedDelay caps the playout delay of synced subscriptions: no
	// frame is held back longer, whatever its stream's or its detector's
	// latency; a frame later than that plays as soon as it arrives
	maxSyncedDelay = 2 * time.Second
	// syncGaps is how many of the latest gaps between analyzed frames
	// estimate the interval at which they are analyzed
	syncGaps = 8
	// how late the detections of a frame reach the media server is judged
	// by the frames analyzed in the last arrivalWindow, once there are
	// arrivalMin of them: their arrivalPercentile, plus arrivalMargin for
	// what is later still. Before, by the stream's latency in the engine,
	// plus playoutMargin for the way here.
	arrivalWindow     = 5 * time.Second
	arrivalMin        = 20
	arrivalPercentile = 99
	arrivalMargin     = 2 * time.Millisecond
)

// arrival is when the first detection of an analyzed frame reached the
// media server, and how long after the frame's capture.
type arrival struct {
	at   time.Time
	late time.Duration
}

// boxMsg is one detection, as sent to the client.
type boxMsg struct {
	ID          string  `json:"id"`
	Label       string  `json:"label,omitempty"`
	Confidence  float32 `json:"confidence,omitempty"`
	X           uint32  `json:"x"`
	Y           uint32  `json:"y"`
	Width       uint32  `json:"width"`
	Height      uint32  `json:"height"`
	FrameWidth  uint32  `json:"frame_width"`
	FrameHeight uint32  `json:"frame_height"`
	// Mask is the object's pixels, as DetectionComponent.image_mask; bits
	// base64 in JSON
	Mask *maskMsg `json:"mask,omitempty"`
	// a detection whose entity is also a track (TrackComponent, as moxgo
	// writes the objects it follows) is drawn as one: in the color of its
	// affiliation (from its ClassificationComponent), with its number
	Affiliation string `json:"affiliation,omitempty"`
	Track       string `json:"track,omitempty"`
}

type maskMsg struct {
	X      uint32 `json:"x"`
	Y      uint32 `json:"y"`
	Width  uint32 `json:"width"`
	Height uint32 `json:"height"`
	Bits   []byte `json:"bits"`
}

// detections tracks what was found in the frames of one component of an
// entity, by frame.
type detections struct {
	camera    string
	component pb.EntityComponent

	mu       sync.Mutex
	latency  time.Duration               // the stream's latency_ms
	byFrame  map[int64]map[string]boxMsg // frame time (ns) → entity → box
	analyzed []int64                     // frame times, ascending, of frames detections were made from
	interval time.Duration               // usual time between analyzed frames; 0: not known yet
	shown    []int64                     // times (ns) of the stream's latest frames (frame), ascending
	arrivals []arrival                   // of the frames analyzed within arrivalWindow, oldest first
	more     chan struct{}               // closed and replaced when a frame is analyzed
	// analyzing says whether a detector takes the stream's frames now
	// (Conn.Analyzing); nil: not known
	analyzing func() bool
	now       func() time.Time // the clock: time.Now, a test's
}

// analyzingOf is conn's Analyzing for one component, or nil.
func analyzingOf(conn *Conn, entity string, component pb.EntityComponent) func() bool {
	if conn.Analyzing == nil {
		return nil
	}
	return func() bool { return conn.Analyzing(entity, component) }
}

func newDetections(camera string, component pb.EntityComponent) *detections {
	return &detections{
		camera:    camera,
		component: component,
		byFrame:   map[int64]map[string]boxMsg{},
		now:       time.Now,
		more:      make(chan struct{}),
	}
}

// settled returns nil once what to draw on a frame of time t is known: a
// frame at or after it was analyzed (see at). Until then, a channel closed
// when another frame is analyzed.
func (d *detections) settled(t time.Time) <-chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if n := len(d.analyzed); n > 0 && d.analyzed[n-1] >= t.UnixNano() {
		return nil
	}
	return d.more
}

// watch follows the world until ctx ends or the watch fails.
func (d *detections) watch(ctx context.Context, w Watcher) error {
	camera := d.camera
	next, err := w(ctx, &pb.EntityFilter{Or: []*pb.EntityFilter{
		// the camera, for its stream's latency
		{Id: &camera},
		// detections; those of this stream's frames are picked here
		{Component: []uint32{uint32(pb.EntityComponent_EntityComponentDetection)}},
	}})
	if err != nil {
		return err
	}
	for {
		ev, err := next()
		if err != nil {
			return err
		}
		d.apply(ev)
	}
}

func (d *detections) apply(ev *pb.EntityChangeEvent) {
	e := ev.GetEntity()
	if e == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if ev.GetT() != pb.EntityChange_EntityChangeUpdated {
		if e.GetId() == d.camera {
			d.latency = 0
		}
		return // a detection that ends stays in the history of its frame
	}
	if e.GetId() == d.camera {
		d.latency = 0
		for _, st := range e.GetStream().GetStreams() {
			if st.GetComponent() == d.component {
				d.latency = time.Duration(st.GetLatencyMs()) * time.Millisecond
			}
		}
	}
	if f := e.GetDetection().GetFrame(); f != nil && f.GetEntityId() == d.camera && f.GetFrom() != nil &&
		f.GetComponent() == d.component {
		t := f.GetFrom().AsTime().UnixNano()
		d.addBox(t, e)
		if !d.isAnalyzed(t) {
			d.arrived(t)
		}
		d.mark(t)
		// a detection of a traced frame reached the media server
		stageSpan(f, "media.detection", time.Now(), attribute.String("hydris.entity.id", e.GetId()))
	}
}

// addBox adds a detection to the boxes of its frame. Called with d.mu held.
func (d *detections) addBox(t int64, e *pb.Entity) {
	boxes := d.byFrame[t]
	if boxes == nil {
		boxes = map[string]boxMsg{}
		d.byFrame[t] = boxes
	}
	det := e.GetDetection()
	b := det.GetImageBbox()
	box := boxMsg{
		ID: e.GetId(), Label: e.GetLabel(), Confidence: det.GetConfidence(),
		X: b.GetX(), Y: b.GetY(), Width: b.GetWidth(), Height: b.GetHeight(),
		FrameWidth: b.GetFrameWidth(), FrameHeight: b.GetFrameHeight(),
	}
	// a mask in an encoding not known here is left out
	if m := det.GetImageMask(); m != nil && m.GetEncoding() <= pb.ImageMaskEncoding_ImageMaskEncodingBitmap {
		box.Mask = &maskMsg{X: m.GetX(), Y: m.GetY(), Width: m.GetWidth(), Height: m.GetHeight(), Bits: m.GetData()}
	}
	if e.GetTrack() != nil {
		box.Affiliation = affiliationOf(e.GetClassification().GetIdentity())
		box.Track = trackNumber(e.GetId())
	}
	boxes[e.GetId()] = box
}

// affiliationOf is the affiliation the map files an identity under, as the
// view's getTrackStatus does: its tracks switches and colors go by it.
func affiliationOf(id pb.ClassificationIdentity) string {
	switch id {
	case pb.ClassificationIdentity_ClassificationIdentityFriend:
		return "blue"
	case pb.ClassificationIdentity_ClassificationIdentityHostile, pb.ClassificationIdentity_ClassificationIdentitySuspect:
		return "red"
	case pb.ClassificationIdentity_ClassificationIdentityNeutral:
		return "neutral"
	case pb.ClassificationIdentity_ClassificationIdentityUnknown, pb.ClassificationIdentity_ClassificationIdentityPending:
		return "unknown"
	default:
		return "unclassified"
	}
}

// trackNumber is the number a tracker gave the object it follows: what
// follows the last "~" of its entity's id (moxgo's are <camera>~moxgo~<n>),
// when that is a number.
func trackNumber(id string) string {
	n := id[strings.LastIndexByte(id, '~')+1:]
	if n == "" || n == id || strings.Trim(n, "0123456789") != "" {
		return ""
	}
	return n
}

// record takes a recorded frame with the detections made from exactly it
// (HistoryService.ReadStream): all of them are in.
func (d *detections) record(t int64, dets []*pb.Entity) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.byFrame[t] = map[string]boxMsg{}
	for _, e := range dets {
		d.addBox(t, e)
	}
	d.mark(t)
}

// mark notes a frame as analyzed, with all its detections in, forgets
// frames too old to be shown, and estimates the interval of analyzed
// frames anew.
func (d *detections) mark(t int64) {
	i := sort.Search(len(d.analyzed), func(i int) bool { return d.analyzed[i] >= t })
	if i == len(d.analyzed) || d.analyzed[i] != t {
		d.analyzed = append(d.analyzed, 0)
		copy(d.analyzed[i+1:], d.analyzed[i:])
		d.analyzed[i] = t
	}
	cut := d.analyzed[len(d.analyzed)-1] - int64(syncHistory)
	n := 0
	for n < len(d.analyzed) && d.analyzed[n] < cut {
		n++
	}
	d.analyzed = d.analyzed[n:]
	for ft := range d.byFrame {
		if ft < cut { // also detections whose frame was never marked
			delete(d.byFrame, ft)
		}
	}
	d.interval = medianGap(d.analyzed)
	close(d.more)
	d.more = make(chan struct{})
}

// isAnalyzed says whether frame t is known to be analyzed. Called with
// d.mu held.
func (d *detections) isAnalyzed(t int64) bool {
	i := sort.Search(len(d.analyzed), func(i int) bool { return d.analyzed[i] >= t })
	return i < len(d.analyzed) && d.analyzed[i] == t
}

// arrived notes the first detection of frame t coming in now. Called with
// d.mu held.
func (d *detections) arrived(t int64) {
	now := d.now()
	cut := 0
	for cut < len(d.arrivals) && now.Sub(d.arrivals[cut].at) > arrivalWindow {
		cut++
	}
	d.arrivals = append(d.arrivals[cut:], arrival{at: now, late: now.Sub(time.Unix(0, t))})
}

// arrivalNeed is how long after its capture a frame is to be shown for its
// detections to be in by then, as they came of late; false while too few
// came to tell. Called with d.mu held.
func (d *detections) arrivalNeed() (time.Duration, bool) {
	now := d.now()
	late := make([]time.Duration, 0, len(d.arrivals))
	for _, a := range d.arrivals {
		if now.Sub(a.at) <= arrivalWindow {
			late = append(late, a.late)
		}
	}
	if len(late) < arrivalMin {
		return 0, false
	}
	slices.Sort(late)
	return late[(len(late)*arrivalPercentile+99)/100-1] + arrivalMargin, true
}

// medianGap is the median of the latest gaps between frame times, 0 with
// none: one slow or skipped frame does not change it.
func medianGap(frames []int64) time.Duration {
	if len(frames) < 2 {
		return 0
	}
	frames = frames[max(0, len(frames)-syncGaps-1):]
	gaps := make([]int64, len(frames)-1)
	for i := range gaps {
		gaps[i] = frames[i+1] - frames[i]
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	return time.Duration(gaps[len(gaps)/2])
}

// frame notes a frame of the stream, of time t, for the stream's frame
// rate (see active).
func (d *detections) frame(t time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	tn := t.UnixNano()
	n := len(d.shown)
	if n > 0 && tn <= d.shown[n-1] {
		return
	}
	if n > syncGaps {
		d.shown = append(d.shown[:0], d.shown[n-syncGaps:]...)
	}
	d.shown = append(d.shown, tn)
}

// active reports whether the stream is analyzed now (a frame of it was,
// within syncStale), and how much later than its fresh a frame has to be
// shown for the detections it is shown with to be there: as late as they
// came here of late (arrivalNeed; until that is known, the stream's latency
// in the engine and playoutMargin for the way here), plus how far after a
// frame, at most, the analyzed frame whose detections it shows can be (see
// at): half the interval of analyzed frames, down to a whole number of the
// stream's frames. A detector that analyzes every frame needs none of it:
// each frame shows its own.
func (d *detections) active() (bool, time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := len(d.analyzed)
	ok := n > 0 && time.Since(time.Unix(0, d.analyzed[n-1])) <= time.Duration(syncStale.Load())
	if !ok && d.analyzing != nil {
		// a detector that finds nothing still analyzes the stream: the
		// view stays synced rather than going live until it finds
		// something again
		ok = d.analyzing()
	}
	ahead := d.interval / 2
	if period := medianGap(d.shown); period > 0 {
		// whole frames, a quarter frame's slack for the two medians'
		// jitter: every 4th frame is 2 frames ahead even when the
		// interval reads 1.95 frame periods
		ahead = (ahead + period/4) / period * period
	}
	need, measured := d.arrivalNeed()
	if !measured {
		need = d.latency + playoutMargin
	}
	return ok, need + ahead
}

// streamLatency is the stream's latency (StreamComponent latency_ms): how
// late after its fresh a frame, or the detections citing it, reach the
// engine. Measured where frames are accepted, before anyone holds them.
func (d *detections) streamLatency() time.Duration {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.latency
}

// at returns the detections to show with a frame of time t: those of the
// analyzed frame nearest to it, the one at or before it on a tie. A frame
// after it counts only within half the interval of analyzed frames, so
// that after a pause the next detections do not show long before their
// frame; until it is known, the one before is shown. frame is that
// frame's time, 0 when there is none.
// stands says whether the detections of analyzed frame a (ns) stand for
// frame t, a later one: until the detector's next result is due. That is
// for frames up to one and a half of the usual interval between analyzed
// frames after a (the half for jitter; a second while the interval is not
// known yet), and, for a frame shown before the next result could have
// come (live, the newest known), until that result is overdue: by the
// stream's latency after that. Called with d.mu held.
func (d *detections) stands(a, t int64) bool {
	next := int64(time.Second)
	if d.interval > 0 {
		next = int64(d.interval * 3 / 2)
	}
	return t-a <= next || d.now().UnixNano() <= a+next+int64(d.latency)
}

func (d *detections) at(t time.Time) (frame int64, boxes []boxMsg) {
	d.mu.Lock()
	defer d.mu.Unlock()
	tn := t.UnixNano()
	i := sort.Search(len(d.analyzed), func(i int) bool { return d.analyzed[i] > tn })
	switch {
	case i < len(d.analyzed) && d.analyzed[i]-tn <= int64(d.interval/2) &&
		(i == 0 || d.analyzed[i]-tn < tn-d.analyzed[i-1]):
		frame = d.analyzed[i]
	case i > 0 && d.stands(d.analyzed[i-1], tn):
		frame = d.analyzed[i-1]
	default:
		// no analyzed frame near enough: whatever was found before is not
		// known to be there any more (see DetectionComponent.frame)
		return 0, []boxMsg{}
	}
	boxes = make([]boxMsg, 0, len(d.byFrame[frame]))
	for _, b := range d.byFrame[frame] {
		boxes = append(boxes, b)
	}
	sort.Slice(boxes, func(i, j int) bool { return boxes[i].ID < boxes[j].ID })
	return frame, boxes
}
