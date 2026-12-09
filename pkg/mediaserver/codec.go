package mediaserver

import (
	"crypto/rand"
	"encoding/binary"
	"strings"
	"sync"

	"github.com/bluenviron/gortsplib/v5/pkg/format/rtph264"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	pb "github.com/projectqai/proto/go"

	"github.com/projectqai/hydris/hal"
)

// Video goes to a client as H264: what a camera sends passes on as it is,
// and what the server encodes itself is H264 where the node can encode it.
// A node that cannot (an image without H264 code, as a container that
// ships none) encodes what it must as VP8, royalty free, and passes H264
// video on as it is, without detections drawn in.

var (
	canEncodeH264 = sync.OnceValue(func() bool { return hal.VideoEncoderAvailable("h264") == nil })
	canEncodeVP8  = sync.OnceValue(func() bool { return hal.VideoEncoderAvailable("vp8") == nil })
)

// outputCodec is the codec a subscription of a component that declares
// declared is sent as: "h264", or "vp8" for what the server encodes on a
// node without an H264 encoder.
func outputCodec(component pb.EntityComponent, declared string) string {
	if canEncodeH264() || !canEncodeVP8() {
		return "h264"
	}
	k, _ := grabKindOf(declared)
	if component != pb.EntityComponent_EntityComponentVideoFrame || k == "jpeg" || strings.HasPrefix(declared, contentTypeJPEG) {
		return "vp8" // encoded here, always
	}
	return "h264"
}

// canEncode says whether the node encodes codec: what is drawn on needs it.
func canEncode(codec string) bool {
	if codec == "vp8" {
		return canEncodeVP8()
	}
	return canEncodeH264()
}

// trackCodec is the WebRTC codec of a track sending codec.
func trackCodec(codec string) webrtc.RTPCodecCapability {
	if codec == "vp8" {
		return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeVP8, ClockRate: h264Clock}
	}
	return webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: h264Clock}
}

// rtpEncoder makes the RTP packets of one frame: the NAL units of an H264
// access unit, or a VP8 frame (one unit).
type rtpEncoder interface {
	Encode(units [][]byte) ([]*rtp.Packet, error)
}

func newRTPEncoder(codec string) (rtpEncoder, error) {
	if codec == "vp8" {
		var seed [2]byte
		_, _ = rand.Read(seed[:])
		return &vp8Encoder{seq: binary.BigEndian.Uint16(seed[:])}, nil
	}
	enc := &rtph264.Encoder{PayloadType: 96, PacketizationMode: 1, PayloadMaxSize: rtpPayloadMax}
	if err := enc.Init(); err != nil {
		return nil, err
	}
	return enc, nil
}

// vp8Encoder packetizes VP8 frames (RFC 7741). The track sets SSRC,
// payload type and time.
type vp8Encoder struct {
	pay codecs.VP8Payloader
	seq uint16
}

func (e *vp8Encoder) Encode(units [][]byte) ([]*rtp.Packet, error) {
	e.pay.EnablePictureID = true
	var out []*rtp.Packet
	for _, frame := range units {
		parts := e.pay.Payload(rtpPayloadMax, frame)
		for i, p := range parts {
			out = append(out, &rtp.Packet{
				Header:  rtp.Header{Version: 2, PayloadType: 96, SequenceNumber: e.seq, Marker: i == len(parts)-1},
				Payload: p,
			})
			e.seq++
		}
	}
	return out, nil
}
