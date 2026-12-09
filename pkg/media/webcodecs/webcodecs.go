// Package webcodecs names codecs as the WebCodecs codec registry does
// (https://www.w3.org/TR/webcodecs-codec-registry/): the codec strings of
// VideoComponent.codec and AudioCodec.codec, and the media types the
// node's own code still speaks (video/H264, video/H265).
package webcodecs

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"strings"

	"github.com/bluenviron/mediacommon/v2/pkg/codecs/h264"

	"github.com/projectqai/hydris/pkg/media/annexb"
)

// media types of H264 and H265 Annex B access units, as the media server,
// the detector and hal speak of them
const (
	ContentTypeH264 = "video/H264"
	ContentTypeH265 = "video/H265"
)

// the four-character codes the codec strings start with, alone when the
// profile is not known yet
const (
	H264 = "avc1"
	H265 = "hvc1"
)

// ContentType is the media type of a video codec string ("avc1.64001F",
// "hev1.1.6.L93.B0"), "" for another codec. A media type ("video/H264") is
// taken as it is, as values written before codec strings have them.
func ContentType(codec string) string {
	fourcc, _, _ := strings.Cut(codec, ".")
	switch strings.ToLower(fourcc) {
	case "avc1", "avc3", "video/h264", "h264":
		return ContentTypeH264
	case "hvc1", "hev1", "video/h265", "video/hevc", "h265", "hevc":
		return ContentTypeH265
	}
	return ""
}

// Codec is the codec string of an access unit of a media type: with the
// profile and level of the SPS it carries, else the bare four-character
// code ("avc1"). "" for a media type that is not H264 or H265.
func Codec(contentType string, au []byte) string {
	ct := ContentType(contentType)
	for _, n := range annexb.Split(au) {
		switch {
		case len(n) == 0:
		case ct == ContentTypeH264 && n[0]&0x1f == 7:
			if c := H264Codec(n); c != "" {
				return c
			}
		case ct == ContentTypeH265 && len(n) > 1 && (n[0]>>1)&0x3f == 33:
			if c := H265Codec(n); c != "" {
				return c
			}
		}
	}
	switch ct {
	case ContentTypeH264:
		return H264
	case ContentTypeH265:
		return H265
	}
	return ""
}

// H264Codec is the codec string of an H264 SPS NAL unit, "avc1.PPCCLL"
// (RFC 6381: profile_idc, the constraint flags, level_idc), "" when it is
// not one.
func H264Codec(sps []byte) string {
	if len(sps) < 4 || sps[0]&0x1f != byte(h264.NALUTypeSPS) {
		return ""
	}
	return fmt.Sprintf("%s.%02X%02X%02X", H264, sps[1], sps[2], sps[3])
}

// H265Codec is the codec string of an H265 SPS NAL unit (ISO/IEC 14496-15
// annex E: "hvc1.1.6.L93.B0"), "" when it is not one.
func H265Codec(sps []byte) string {
	b := h264.EmulationPreventionRemove(sps)
	// the NAL header (2), the VPS id and sub-layers (1), then
	// profile_tier_level: space, tier, profile (1), compatibility flags
	// (4), constraint flags (6), level (1)
	if len(b) < 15 || (b[0]>>1)&0x3f != 33 {
		return ""
	}
	p := b[3]
	var s strings.Builder
	s.WriteString(H265 + ".")
	if space := p >> 6; space > 0 {
		s.WriteByte('A' + space - 1)
	}
	fmt.Fprintf(&s, "%d.%X.", p&0x1f, bits.Reverse32(binary.BigEndian.Uint32(b[4:8])))
	if p&0x20 != 0 {
		s.WriteByte('H')
	} else {
		s.WriteByte('L')
	}
	fmt.Fprintf(&s, "%d", b[14])
	constraints := b[8:14]
	for len(constraints) > 0 && constraints[len(constraints)-1] == 0 {
		constraints = constraints[:len(constraints)-1]
	}
	for _, c := range constraints {
		fmt.Fprintf(&s, ".%X", c)
	}
	return s.String()
}
