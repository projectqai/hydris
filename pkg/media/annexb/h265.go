package annexb

import "github.com/bluenviron/mediacommon/v2/pkg/codecs/h265"

// H265Params tracks the parameter sets of an H265 stream and makes every
// keyframe self-contained, as Params does for H264.
type H265Params struct {
	VPS, SPS, PPS []byte
}

// Prepare takes the NAL units of one access unit, remembers parameter sets,
// and reports whether it is a keyframe (IRAP). A keyframe gets the current
// VPS, SPS and PPS prepended when it carries none. A keyframe before any
// parameter set is not a usable one.
func (p *H265Params) Prepare(nalus [][]byte) ([][]byte, bool) {
	var key, hasPS bool
	for _, n := range nalus {
		if len(n) < 2 {
			continue
		}
		switch t := h265.NALUType((n[0] >> 1) & 0x3f); {
		case t == h265.NALUType_VPS_NUT:
			p.VPS, hasPS = append(p.VPS[:0], n...), true
		case t == h265.NALUType_SPS_NUT:
			p.SPS, hasPS = append(p.SPS[:0], n...), true
		case t == h265.NALUType_PPS_NUT:
			p.PPS, hasPS = append(p.PPS[:0], n...), true
		case t >= h265.NALUType_BLA_W_LP && t <= h265.NALUType_CRA_NUT:
			key = true
		}
	}
	if !key || p.VPS == nil || p.SPS == nil || p.PPS == nil {
		return nalus, false
	}
	if hasPS {
		return nalus, true
	}
	return append([][]byte{p.VPS, p.SPS, p.PPS}, nalus...), true
}

// H265SPSSize is the display size an H265 SPS NAL unit says: the coded
// size with its conformance window applied. 0, 0 when it does not parse.
func H265SPSSize(sps []byte) (width, height int) {
	var s h265.SPS
	if err := s.Unmarshal(sps); err != nil {
		return 0, 0
	}
	if w, h := s.Width(), s.Height(); w > 0 && h > 0 {
		return w, h
	}
	return 0, 0
}
