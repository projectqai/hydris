package annexb

import (
	"bytes"
	"testing"
)

var (
	testSPS = []byte{0x67, 0x42, 0xc0, 0x1f, 0xda}
	testPPS = []byte{0x68, 0xce, 0x3c, 0x80}
	testIDR = []byte{0x65, 0x88, 0x84, 0x00, 0x33}
	testP   = []byte{0x41, 0x9a, 0x02, 0x04}
)

func TestReadAnnexBSplitsAccessUnits(t *testing.T) {
	stream := Join([][]byte{testSPS, testPPS, testIDR, testP, testP, testSPS, testPPS, testIDR})
	var aus [][][]byte
	_ = Read(bytes.NewReader(stream), func(n [][]byte) { aus = append(aus, n) })
	want := []int{3, 1, 1, 3} // SPS+PPS+IDR, P, P, SPS+PPS+IDR
	if len(aus) != len(want) {
		t.Fatalf("got %d access units, want %d", len(aus), len(want))
	}
	for i, n := range want {
		if len(aus[i]) != n {
			t.Errorf("access unit %d has %d NAL units, want %d", i, len(aus[i]), n)
		}
	}
	if !bytes.Equal(aus[0][2], testIDR) {
		t.Errorf("first access unit's IDR = %x, want %x", aus[0][2], testIDR)
	}
}

func TestParamsMakeKeyframesSelfContained(t *testing.T) {
	var p Params
	// a keyframe before any parameter set cannot be decoded
	if _, key, _ := p.Prepare([][]byte{testIDR}); key {
		t.Error("IDR without SPS/PPS counted as a keyframe")
	}
	if _, key, cfg := p.Prepare([][]byte{testSPS, testPPS, testIDR}); !key || !bytes.Equal(cfg, Join([][]byte{testSPS, testPPS})) {
		t.Errorf("keyframe = %v, config = %x", key, cfg)
	}
	// a later IDR without in-band parameter sets gets them prepended
	out, key, _ := p.Prepare([][]byte{testIDR})
	if !key || len(out) != 3 || !bytes.Equal(out[0], testSPS) || !bytes.Equal(out[1], testPPS) {
		t.Errorf("IDR alone became %d NAL units, keyframe %v", len(out), key)
	}
	if _, key, _ := p.Prepare([][]byte{testP}); key {
		t.Error("P frame counted as a keyframe")
	}
}

func TestSplitAnnexBRoundTrip(t *testing.T) {
	in := [][]byte{testSPS, testPPS, testIDR}
	out := Split(Join(in))
	if len(out) != len(in) {
		t.Fatalf("got %d NAL units, want %d", len(out), len(in))
	}
	for i := range in {
		if !bytes.Equal(in[i], out[i]) {
			t.Errorf("NAL unit %d = %x, want %x", i, out[i], in[i])
		}
	}
}

// A keyframe that carries its parameter sets twice (a decoder
// configuration prepended to one that had its own) has each once, first.
func TestPrepareDeduplicatesParameterSets(t *testing.T) {
	sps, pps, idr, sei := []byte{0x67, 1, 2}, []byte{0x68, 3}, []byte{0x65, 0x88, 4}, []byte{0x06, 5}
	var p Params
	out, key, _ := p.Prepare([][]byte{sps, pps, sei, sps, pps, idr})
	if !key {
		t.Fatal("not a keyframe")
	}
	want := [][]byte{sps, pps, sei, idr}
	if len(out) != len(want) {
		t.Fatalf("got %x, want %x", out, want)
	}
	for i := range want {
		if !bytes.Equal(out[i], want[i]) {
			t.Fatalf("got %x, want %x", out, want)
		}
	}
	// one without: the last ones seen
	out, _, _ = p.Prepare([][]byte{idr})
	if len(out) != 3 || !bytes.Equal(out[0], sps) || !bytes.Equal(out[1], pps) {
		t.Fatalf("got %x", out)
	}
}
