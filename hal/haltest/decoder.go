package haltest

import (
	"bufio"
	"bytes"
	"crypto/md5" //nolint:gosec // matching ffmpeg's framemd5, not security
	"encoding/hex"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/pkg/media/annexb"
)

// DecoderClips are the H264 test clips (testdata/h264, see gen.sh there):
// Constrained Baseline, Main (CABAC, 3 references), High with B pictures,
// High in 4 slices, and a small Baseline one.
var DecoderClips = []string{"cbp", "main", "highb", "slices", "small"}

// NeedVideoDecoderFrom skips t when backend cannot decode codec here, or
// fails it when RequireEncodersEnv names it (it names decoders as well).
func NeedVideoDecoderFrom(t testing.TB, backend, codec string) {
	t.Helper()
	d, err := hal.OpenVideoDecoderFrom(backend, codec)
	if err == nil {
		d.Close()
		return
	}
	if slices.Contains(strings.Split(os.Getenv(RequireEncodersEnv), ","), backend) {
		t.Fatalf("%v (%s names %s)", err, RequireEncodersEnv, backend)
	}
	t.Skip(err)
}

// clip is a test clip: its access units, in decode order, and the MD5 of
// each picture ffmpeg decodes from it.
type clip struct {
	aus  [][]byte
	md5s []string
	w, h int
}

func testdata() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "testdata", "h264")
}

func loadClip(t *testing.T, name string) clip {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(testdata(), name+".h264"))
	if err != nil {
		t.Fatal(err)
	}
	var c clip
	var au [][]byte
	flush := func() {
		if len(au) > 0 {
			c.aus = append(c.aus, annexb.Join(au))
			au = nil
		}
	}
	for _, n := range annexb.Split(data) {
		if len(n) == 0 {
			continue
		}
		switch h264.NALUType(n[0] & 0x1f) {
		case h264.NALUTypeAccessUnitDelimiter:
			flush()
			continue
		case h264.NALUTypeSPS:
			var sps h264.SPS
			if err := sps.Unmarshal(n); err != nil {
				t.Fatal(err)
			}
			c.w, c.h = sps.Width(), sps.Height()
		}
		au = append(au, n)
	}
	flush()
	f, err := os.Open(filepath.Join(testdata(), name+".md5"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); l != "" {
			c.md5s = append(c.md5s, l)
		}
	}
	if len(c.aus) != len(c.md5s) {
		t.Fatalf("%s: %d access units, %d pictures", name, len(c.aus), len(c.md5s))
	}
	return c
}

// pictureMD5 is the MD5 of a picture's planes, packed, as ffmpeg's
// framemd5 has it.
func pictureMD5(m *image.YCbCr) string {
	h := md5.New() //nolint:gosec // see the import
	w, ht := m.Rect.Dx(), m.Rect.Dy()
	x0, y0 := m.Rect.Min.X, m.Rect.Min.Y
	for y := range ht {
		i := m.YOffset(x0, y0+y)
		h.Write(m.Y[i : i+w])
	}
	cw, ch := (w+1)/2, (ht+1)/2
	for _, p := range [][]byte{m.Cb, m.Cr} {
		for y := range ch {
			i := m.COffset(x0, y0+2*y)
			h.Write(p[i : i+cw])
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// isKey says whether an access unit is an IDR picture.
func isKey(au []byte) bool {
	for _, n := range annexb.Split(au) {
		if len(n) > 0 && h264.NALUType(n[0]&0x1f) == h264.NALUTypeIDR {
			return true
		}
	}
	return false
}

// isRef says whether an access unit's picture is a reference (nal_ref_idc).
func isRef(au []byte) bool {
	for _, n := range annexb.Split(au) {
		if len(n) > 0 && n[0]&0x1f == 1 {
			return n[0]&0x60 != 0
		}
	}
	return false
}

// VideoDecoderConformance checks what every hal.VideoDecoder promises, for
// backend, on clips (DecoderClips when none are named): each access unit
// gives its own picture at once, in decode order, the very picture ffmpeg
// decodes; after a lost reference picture none until the next keyframe;
// a change of size in the stream; garbage passed over.
func VideoDecoderConformance(t *testing.T, backend string, clips ...string) {
	NeedVideoDecoderFrom(t, backend, "h264")
	if len(clips) == 0 {
		clips = DecoderClips
	}
	open := func(t *testing.T) hal.VideoDecoder {
		t.Helper()
		d, err := hal.OpenVideoDecoderFrom(backend, "h264")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Close)
		return d
	}
	for _, name := range clips {
		t.Run(name, func(t *testing.T) {
			c := loadClip(t, name)
			d := open(t)
			seen := map[string]bool{}
			for i, au := range c.aus {
				img, err := d.Decode(au)
				if err != nil {
					t.Fatalf("access unit %d: %v", i, err)
				}
				if img == nil {
					t.Fatalf("access unit %d: no picture; each must give its own at once", i)
				}
				if img.Rect.Dx() != c.w || img.Rect.Dy() != c.h || img.SubsampleRatio != image.YCbCrSubsampleRatio420 {
					t.Fatalf("access unit %d: %v %v, want %dx%d 4:2:0", i, img.Rect, img.SubsampleRatio, c.w, c.h)
				}
				sum := pictureMD5(img)
				if !slices.Contains(c.md5s, sum) {
					t.Fatalf("access unit %d: a picture ffmpeg does not decode", i)
				}
				if seen[sum] {
					t.Fatalf("access unit %d: the picture of another", i)
				}
				seen[sum] = true
			}
		})
	}

	// a reference picture lost: nothing until the next keyframe, then
	// pictures as they should be
	t.Run("gap", func(t *testing.T) {
		name := "main"
		if !slices.Contains(clips, name) {
			name = clips[0]
		}
		c := loadClip(t, name)
		d := open(t)
		lost := -1
		for i := 1; i < len(c.aus); i++ {
			if !isKey(c.aus[i]) && isRef(c.aus[i]) && i+1 < len(c.aus) && !isKey(c.aus[i+1]) {
				lost = i
				break
			}
		}
		if lost < 0 {
			t.Skip("no reference picture to lose")
		}
		after := false // past the next keyframe
		for i, au := range c.aus {
			if i == lost {
				continue
			}
			img, err := d.Decode(au)
			if err != nil {
				t.Fatalf("access unit %d: %v", i, err)
			}
			after = after || (i > lost && isKey(au))
			switch {
			case i > lost && !after && img != nil:
				t.Fatalf("access unit %d after losing %d: a picture before the next keyframe (a guess)", i, lost)
			case (i < lost || after) && img == nil:
				t.Fatalf("access unit %d: no picture", i)
			case img != nil && !slices.Contains(c.md5s, pictureMD5(img)):
				t.Fatalf("access unit %d: a picture ffmpeg does not decode", i)
			}
		}
	})

	// the size changes with a new SPS: one stream after another
	t.Run("resize", func(t *testing.T) {
		a, b := loadClip(t, clips[len(clips)-1]), loadClip(t, clips[0])
		if a.w == b.w && a.h == b.h {
			t.Skip("clips of one size")
		}
		d := open(t)
		for k, c := range []clip{a, b} {
			for i, au := range c.aus[:min(len(c.aus), 12)] {
				img, err := d.Decode(au)
				if err != nil {
					t.Fatalf("clip %d, access unit %d: %v", k, i, err)
				}
				if img == nil || img.Rect.Dx() != c.w || img.Rect.Dy() != c.h || !slices.Contains(c.md5s, pictureMD5(img)) {
					t.Fatalf("clip %d, access unit %d: wrong picture after a change of size", k, i)
				}
			}
		}
	})

	// garbage gives no picture and no error, and the stream goes on at its
	// next keyframe
	t.Run("garbage", func(t *testing.T) {
		c := loadClip(t, clips[0])
		d := open(t)
		junk := append([]byte{0, 0, 0, 1, 0x65}, bytes.Repeat([]byte{0xa5, 0x3c, 0x01}, 300)...)
		if img, err := d.Decode(junk); err != nil || img != nil {
			t.Fatalf("garbage: picture %v, error %v", img != nil, err)
		}
		for i, au := range c.aus {
			img, err := d.Decode(au)
			if err != nil {
				t.Fatalf("access unit %d after garbage: %v", i, err)
			}
			if img == nil || !slices.Contains(c.md5s, pictureMD5(img)) {
				t.Fatalf("access unit %d after garbage: no right picture", i)
			}
		}
	})
}
