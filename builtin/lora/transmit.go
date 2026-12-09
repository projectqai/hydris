package lora

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/structpb"
)

const forwarderTTL = 35 * time.Second // a few of the forwarder's 10 s keepalives

var errNoForwarder = errors.New("no packet forwarder is asking for downlinks")

// txRadio is how a downlink is sent: what its txpk says besides the frame.
type txRadio struct {
	freqMHz  float64
	datr     string
	codr     string
	powerDBm int
	ipol     bool
}

// txRadioFrom reads the instance's tx_* settings. Without tx_freq_mhz nothing is sent.
func txRadioFrom(cfg *structpb.Struct) (txRadio, bool) {
	f := cfg.GetFields()
	r := txRadio{freqMHz: f["tx_freq_mhz"].GetNumberValue(), datr: "SF10BW125", codr: "4/5", powerDBm: 14}
	if r.freqMHz <= 0 {
		return txRadio{}, false
	}
	if v := f["tx_datr"].GetStringValue(); v != "" {
		r.datr = v
	}
	if v := f["tx_codr"].GetStringValue(); v != "" {
		r.codr = v
	}
	if v := f["tx_power_dbm"].GetNumberValue(); v > 0 {
		r.powerDBm = int(v)
	}
	r.ipol = f["tx_ipol"].GetBoolValue()
	return r, true
}

type txpk struct {
	Imme bool    `json:"imme"`
	Freq float64 `json:"freq"`
	Rfch int     `json:"rfch"`
	Powe int     `json:"powe"`
	Modu string  `json:"modu"`
	Datr string  `json:"datr"`
	Codr string  `json:"codr"`
	Ipol bool    `json:"ipol"`
	Size int     `json:"size"`
	Data string  `json:"data"`
}

func (r txRadio) txpk(frame []byte) txpk {
	return txpk{Imme: true, Freq: r.freqMHz, Powe: r.powerDBm, Modu: "LORA", Datr: r.datr, Codr: r.codr, Ipol: r.ipol,
		Size: len(frame), Data: base64.StdEncoding.EncodeToString(frame)}
}

// downlink sends frames to the packet forwarder that last asked for them with PULL_DATA.
type downlink struct {
	conn   net.PacketConn
	radio  txRadio
	logger *slog.Logger

	mu   sync.Mutex
	addr net.Addr
	seen time.Time
}

// handle takes the packets of the read loop that a downlink needs.
func (d *downlink) handle(pkt gwmpPacket, from net.Addr, now time.Time) {
	switch pkt.kind {
	case gwmpPullData:
		d.mu.Lock()
		d.addr, d.seen = from, now
		d.mu.Unlock()
	case gwmpTxAck:
		if err := txAckError(pkt.body); err != nil {
			d.logger.Warn("lora: frame not sent", "error", err)
		}
	case gwmpSendFrame:
		d.sendFrom(from, pkt.body)
	}
}

func txAckError(body []byte) error {
	var ack struct {
		Ack struct {
			Error string `json:"error"`
		} `json:"txpk_ack"`
	}
	if json.Unmarshal(body, &ack) != nil || ack.Ack.Error == "" || ack.Ack.Error == "NONE" {
		return nil
	}
	return fmt.Errorf("the packet forwarder refused the downlink: %s", ack.Ack.Error)
}

// sendFrom sends the frame of a send datagram, which only this host may give.
func (d *downlink) sendFrom(from net.Addr, frame []byte) {
	if !peerAddr(from).IsLoopback() || len(frame) < frameHeaderSize || len(frame) > maxFrameSize {
		d.logger.Warn("lora: send datagram dropped", "peer", from, "bytes", len(frame))
		return
	}
	if err := d.transmit(frame); err != nil {
		d.logger.Warn("lora: frame not sent", "error", err)
	}
}

// transmit hands the frame to the forwarder, which says in a TX_ACK if it refuses it.
func (d *downlink) transmit(frame []byte) error {
	d.mu.Lock()
	addr, seen := d.addr, d.seen
	d.mu.Unlock()
	if addr == nil || time.Since(seen) > forwarderTTL {
		return errNoForwarder
	}
	body, err := json.Marshal(map[string]txpk{"txpk": d.radio.txpk(frame)})
	if err != nil {
		return err
	}
	_, err = d.conn.WriteTo(append([]byte{gwmpVersion, 0, 0, gwmpPullResp}, body...), addr)
	return err
}
