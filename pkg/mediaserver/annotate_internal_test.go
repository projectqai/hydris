package mediaserver

import (
	"testing"

	pb "github.com/projectqai/proto/go"
)

func TestAffiliationOf(t *testing.T) {
	for id, want := range map[pb.ClassificationIdentity]string{
		pb.ClassificationIdentity_ClassificationIdentityFriend:  "blue",
		pb.ClassificationIdentity_ClassificationIdentityHostile: "red",
		pb.ClassificationIdentity_ClassificationIdentitySuspect: "red",
		pb.ClassificationIdentity_ClassificationIdentityNeutral: "neutral",
		pb.ClassificationIdentity_ClassificationIdentityPending: "unknown",
		pb.ClassificationIdentity_ClassificationIdentityInvalid: "unclassified",
	} {
		if got := affiliationOf(id); got != want {
			t.Errorf("%v: %q, want %q", id, got, want)
		}
	}
}

func TestTrackNumber(t *testing.T) {
	for id, want := range map[string]string{
		"reolink.device.1.sub~moxgo~3": "3",
		"cam~moxgo~12":                 "12",
		"cam~moxgo~x":                  "",
		"plain":                        "",
		"cam~":                         "",
	} {
		if got := trackNumber(id); got != want {
			t.Errorf("%q: %q, want %q", id, got, want)
		}
	}
}

// A detection whose entity is a track is drawn as a track: in its
// affiliation's color, with its number; a plain detection in green.
func TestDrawTrackStyle(t *testing.T) {
	newFrame := func() *canvas {
		f := &canvas{W: 64, H: 48, Y: make([]byte, 64*48), Cb: make([]byte, 32*24), Cr: make([]byte, 32*24)}
		for i := range f.Cb {
			f.Cb[i], f.Cr[i] = 128, 128
		}
		return f
	}
	box := boxMsg{ID: "cam~moxgo~3", Label: "person", X: 10, Y: 20, Width: 20, Height: 20, FrameWidth: 64, FrameHeight: 48}
	edge := func(f *canvas) [3]byte { // a pixel of the box's left edge
		x, y := 10, 30
		return [3]byte{f.Y[y*f.W+x], f.Cb[(y/2)*(f.W/2)+x/2], f.Cr[(y/2)*(f.W/2)+x/2]}
	}

	f := newFrame()
	drawDetections(f, []boxMsg{box})
	if got := edge(f); got != boxColor {
		t.Errorf("detection drawn in %v, want green %v", got, boxColor)
	}

	box.Affiliation, box.Track = "red", "3"
	f = newFrame()
	drawDetections(f, []boxMsg{box})
	if got := edge(f); got != affiliationColors["red"] {
		t.Errorf("hostile track drawn in %v, want %v", got, affiliationColors["red"])
	}
	if _, _, label := styleOf(box, 2); label != "person #3" {
		t.Errorf("track label %q, want person #3", label)
	}
	box.Confidence = 0.87
	if _, _, label := styleOf(box, 2); label != "person #3 87%" {
		t.Errorf("track label %q", label)
	}
}
