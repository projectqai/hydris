package lora

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
)

var testEUI = [gwmpEUILen]byte{1, 2, 3, 4, 5, 6, 7, 8}

func TestParseGWMPCarriesTheEUI(t *testing.T) {
	for _, kind := range []byte{gwmpPushData, gwmpPullData, gwmpTxAck} {
		pkt, err := parseGWMP(append([]byte{gwmpVersion, 1, 2, kind}, append(testEUI[:], '{', '}')...))
		if err != nil || pkt.eui != testEUI || string(pkt.body) != "{}" {
			t.Errorf("kind %d: eui=%v body=%q err=%v", kind, pkt.eui, pkt.body, err)
		}
	}
	if _, err := parseGWMP([]byte{gwmpVersion, 1, 2, gwmpTxAck, 1, 2}); err == nil {
		t.Error("a TX_ACK shorter than its EUI header parsed")
	}
}

func TestTxRadioFromNeedsAFrequency(t *testing.T) {
	if _, ok := txRadioFrom(nil); ok {
		t.Error("an instance with no tx_freq_mhz can send")
	}
	cfg, _ := structpb.NewStruct(map[string]any{"tx_freq_mhz": 869.525})
	r, ok := txRadioFrom(cfg)
	if !ok || r.freqMHz != 869.525 || r.datr != "SF10BW125" || r.codr != "4/5" || r.powerDBm != 14 || r.ipol {
		t.Errorf("defaults = %+v, %v", r, ok)
	}
	cfg, _ = structpb.NewStruct(map[string]any{"tx_freq_mhz": 868.1, "tx_datr": "SF12BW125", "tx_codr": "4/8", "tx_power_dbm": 10, "tx_ipol": true})
	r, _ = txRadioFrom(cfg)
	if r.datr != "SF12BW125" || r.codr != "4/8" || r.powerDBm != 10 || !r.ipol {
		t.Errorf("config = %+v", r)
	}
}

func TestParseGWMPSendFrameCarriesItsFrame(t *testing.T) {
	pkt, err := parseGWMP([]byte{gwmpVersion, 1, 2, gwmpSendFrame, 0x50, 1, 2})
	if err != nil || pkt.kind != gwmpSendFrame || !bytes.Equal(pkt.body, []byte{0x50, 1, 2}) {
		t.Errorf("kind=%d body=%x err=%v", pkt.kind, pkt.body, err)
	}
	if pkt.reply() != nil {
		t.Error("a send datagram got a reply")
	}
}

func TestSendDatagramBecomesADownlinkForThePullingForwarder(t *testing.T) {
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = server.Close() }()
	fwd, err := net.DialUDP("udp", nil, server.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fwd.Close() }()
	dl := &downlink{conn: server, radio: txRadio{freqMHz: 869.525, datr: "SF10BW125", codr: "4/5", powerDBm: 14}, logger: slog.New(slog.DiscardHandler)}
	host := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 4000}
	send := func(from net.Addr, frame []byte) {
		dl.handle(gwmpPacket{kind: gwmpSendFrame, body: frame}, from, time.Now())
	}

	if err := dl.transmit([]byte{0x50}); err != errNoForwarder {
		t.Fatalf("with no forwarder: %v", err)
	}
	dl.handle(gwmpPacket{kind: gwmpPullData, eui: testEUI}, fwd.LocalAddr(), time.Now())

	for _, tc := range []struct {
		from  net.Addr
		frame []byte
	}{
		{&net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 4000}, []byte{0x50}},
		{host, nil},
		{host, make([]byte, maxFrameSize+1)},
	} {
		send(tc.from, tc.frame)
	}
	buf := make([]byte, 512)
	_ = fwd.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, err := fwd.Read(buf); err == nil {
		t.Fatalf("a datagram that should be dropped became the downlink %x", buf[:n])
	}

	frame := []byte{0x50, 1, 2, 3}
	send(host, frame)
	_ = fwd.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := fwd.Read(buf)
	if err != nil || buf[0] != gwmpVersion || buf[3] != gwmpPullResp {
		t.Fatalf("read %x, %v", buf[:n], err)
	}
	var body map[string]txpk
	if err := json.Unmarshal(buf[4:n], &body); err != nil {
		t.Fatal(err)
	}
	got := body["txpk"]
	data, _ := base64.StdEncoding.DecodeString(got.Data)
	if !got.Imme || got.Freq != 869.525 || got.Datr != "SF10BW125" || got.Codr != "4/5" || got.Powe != 14 || got.Ipol ||
		got.Size != len(frame) || !bytes.Equal(data, frame) {
		t.Errorf("txpk = %+v", got)
	}
}

func TestDownlinkForgetsAForwarderThatWentQuiet(t *testing.T) {
	dl := &downlink{logger: slog.New(slog.DiscardHandler)}
	dl.handle(gwmpPacket{kind: gwmpPullData, eui: testEUI}, &net.UDPAddr{}, time.Now().Add(-2*forwarderTTL))
	if err := dl.transmit([]byte{0x50}); err != errNoForwarder {
		t.Errorf("transmit = %v, want %v after the keepalives stopped", err, errNoForwarder)
	}
}
