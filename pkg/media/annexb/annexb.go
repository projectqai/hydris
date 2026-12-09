// Package annexb handles H264 access units in Annex B: NAL units, each
// preceded by a 4-byte start code, as they travel through entity streams.
// A keyframe carries its SPS and PPS in-band, so any reader can start
// decoding there.
package annexb

import (
	"bytes"
	"io"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"
)

var startCode = []byte{0, 0, 0, 1}

// Join joins NAL units into one Annex B access unit.
func Join(nalus [][]byte) []byte {
	n := 0
	for _, u := range nalus {
		n += 4 + len(u)
	}
	au := make([]byte, 0, n)
	for _, u := range nalus {
		if len(u) == 0 {
			continue
		}
		au = append(au, startCode...)
		au = append(au, u...)
	}
	return au
}

// Split splits an Annex B access unit into its NAL units. The returned
// slices alias au.
func Split(au []byte) [][]byte {
	var nalus [][]byte
	pos := findSC(au, 0)
	for pos >= 0 {
		start := pos + 3
		if au[pos+2] == 0 {
			start = pos + 4
		}
		next := findSC(au, start)
		end := next
		if end < 0 {
			end = len(au)
		}
		for end > start && au[end-1] == 0 {
			end--
		}
		if end > start {
			nalus = append(nalus, au[start:end])
		}
		pos = next
	}
	return nalus
}

func findSC(buf []byte, off int) int {
	for i := off; i+2 < len(buf); i++ {
		if buf[i] == 0 && buf[i+1] == 0 && (buf[i+2] == 1 || (i+3 < len(buf) && buf[i+2] == 0 && buf[i+3] == 1)) {
			return i
		}
	}
	return -1
}

// Params tracks the latest SPS and PPS of a stream and makes every keyframe
// self-contained.
type Params struct {
	SPS, PPS []byte
	// Width and Height are the picture size the SPS says, cropping
	// applied: what is displayed. 0 until an SPS that parses was seen.
	// The SPS is parsed only when it changes.
	Width, Height int
}

// Prepare takes the NAL units of one access unit, remembers parameter sets,
// and reports whether it is a keyframe. A keyframe gets the current SPS/PPS
// prepended when it lacks them. config is the Annex B SPS+PPS in effect,
// set only for keyframes. An IDR before any parameter set is not a usable
// keyframe.
func (p *Params) Prepare(nalus [][]byte) (out [][]byte, keyframe bool, config []byte) {
	var params [][]byte // the parameter sets the access unit carries, each once
	for _, n := range nalus {
		if len(n) == 0 {
			continue
		}
		switch h264.NALUType(n[0] & 0x1f) {
		case h264.NALUTypeSPS:
			if !bytes.Equal(p.SPS, n) {
				p.SPS = append(p.SPS[:0], n...)
				p.Width, p.Height = SPSSize(n)
			}
			params = appendOnce(params, n)
		case h264.NALUTypePPS:
			p.PPS = append(p.PPS[:0], n...)
			params = appendOnce(params, n)
		case h264.NALUTypeIDR:
			keyframe = true
		}
	}
	if !keyframe || p.SPS == nil || p.PPS == nil {
		return nalus, false, nil
	}
	// a keyframe starts with its parameter sets, each once: those it
	// carries (a recorded keyframe may carry them twice, which Safari's
	// decoder refuses), or the last ones seen
	if !hasType(params, h264.NALUTypeSPS) || !hasType(params, h264.NALUTypePPS) {
		params = [][]byte{p.SPS, p.PPS}
	}
	out = make([][]byte, 0, len(nalus)+2)
	out = append(out, params...)
	for _, n := range nalus {
		if len(n) == 0 {
			continue
		}
		if t := h264.NALUType(n[0] & 0x1f); t == h264.NALUTypeSPS || t == h264.NALUTypePPS {
			continue
		}
		out = append(out, n)
	}
	return out, true, Join([][]byte{p.SPS, p.PPS})
}

// SPSSize is the display size an H264 SPS NAL unit says: the coded size
// with its frame cropping applied. 0, 0 when it does not parse.
func SPSSize(sps []byte) (width, height int) {
	var s h264.SPS
	if err := s.Unmarshal(sps); err != nil {
		return 0, 0
	}
	if w, h := s.Width(), s.Height(); w > 0 && h > 0 {
		return w, h
	}
	return 0, 0
}

// appendOnce appends n unless an equal NAL unit is in list already.
func appendOnce(list [][]byte, n []byte) [][]byte {
	for _, m := range list {
		if bytes.Equal(m, n) {
			return list
		}
	}
	return append(list, n)
}

// hasType reports whether an H264 NAL unit of type t is in list.
func hasType(list [][]byte, t h264.NALUType) bool {
	for _, n := range list {
		if h264.NALUType(n[0]&0x1f) == t {
			return true
		}
	}
	return false
}

// firstSlice reports whether a slice NAL unit starts its picture:
// first_mb_in_slice, the first field of the slice header, is ue(v) 0, which
// is the single bit 1.
func firstSlice(n []byte) bool {
	return len(n) > 1 && n[1]&0x80 != 0
}

// Read reads an Annex B elementary stream and calls emit with each complete
// access unit's NAL units, in order. It returns when r fails.
func Read(r io.Reader, emit func(nalus [][]byte)) error {
	var buf []byte
	var pending [][]byte
	hadVCL := false

	flush := func() {
		if len(pending) > 0 {
			emit(pending)
		}
		pending = nil
		hadVCL = false
	}
	nalu := func(n []byte) {
		if len(n) == 0 {
			return
		}
		typ := h264.NALUType(n[0] & 0x1f)
		isVCL := typ >= h264.NALUTypeNonIDR && typ <= h264.NALUTypeIDR
		// a new access unit starts, after the previous one's slices, at an
		// access unit delimiter, a parameter set, SEI, or the first slice
		// of a picture; further slices of the same picture belong to it
		if hadVCL && ((isVCL && firstSlice(n)) || typ == h264.NALUTypeSPS || typ == h264.NALUTypePPS ||
			typ == h264.NALUTypeSEI || typ == h264.NALUTypeAccessUnitDelimiter) {
			flush()
		}
		if typ == h264.NALUTypeAccessUnitDelimiter {
			return
		}
		pending = append(pending, append([]byte(nil), n...))
		if isVCL {
			hadVCL = true
		}
	}

	tmp := make([]byte, 64<<10)
	scPos := -1
	for {
		n, readErr := r.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			for {
				if scPos < 0 {
					sc := findSC(buf, 0)
					if sc < 0 {
						buf = buf[:0]
						break
					}
					scPos = sc
				}
				start := scPos + 3
				if start < len(buf) && buf[scPos+2] == 0 {
					start = scPos + 4
				}
				next := findSC(buf, start)
				if next < 0 {
					break
				}
				end := next
				for end > start && buf[end-1] == 0 {
					end--
				}
				nalu(buf[start:end])
				scPos = next
			}
			if scPos > 0 {
				copy(buf, buf[scPos:])
				buf = buf[:len(buf)-scPos]
				scPos = 0
			} else if scPos < 0 {
				buf = buf[:0]
			}
		}
		if readErr != nil {
			if scPos >= 0 {
				start := scPos + 3
				if start < len(buf) && buf[scPos+2] == 0 {
					start = scPos + 4
				}
				if start < len(buf) {
					nalu(buf[start:])
				}
			}
			flush()
			return readErr
		}
	}
}
