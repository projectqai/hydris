package view

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	pb "github.com/projectqai/proto/go"
	"github.com/wlynxg/anet"
	"google.golang.org/grpc"
)

// pushRecorder is a world client that records pushes; nothing else is called.
type pushRecorder struct {
	pb.WorldServiceClient
	pushed []*pb.Entity
}

func (r *pushRecorder) Push(_ context.Context, req *pb.EntityChangeRequest, _ ...grpc.CallOption) (*pb.EntityChangeResponse, error) {
	r.pushed = append(r.pushed, req.Changes...)
	return &pb.EntityChangeResponse{Accepted: true}, nil
}

const (
	meshChat = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><event version="2.0" uid="GeoChat.ANDROID-other.All Chat Rooms.m-1" type="b-t-f" time="2026-11-19T15:54:27.000Z" start="2026-11-19T15:54:27.000Z" stale="2026-11-20T15:54:27.000Z" how="h-g-i-g-o"><point lat="52.5" lon="13.5" hae="0" ce="9999999.0" le="9999999.0"/><detail><__chat parent="RootContactGroup" groupOwner="false" messageId="m-1" chatroom="All Chat Rooms" id="All Chat Rooms" senderCallsign="OTHER"><chatgrp uid0="ANDROID-other" uid1="All Chat Rooms" id="All Chat Rooms"/></__chat><link uid="ANDROID-other" type="a-f-G-U-C" relation="p-p"/><remarks source="BAO.F.ATAK.ANDROID-other" to="All Chat Rooms" time="2026-11-19T15:54:27.000Z">hi mesh</remarks></detail></event>`
	selfSA   = `<event version="2.0" uid="ANDROID-self" type="a-f-G-U-C" time="2026-11-19T15:54:27Z" start="2026-11-19T15:54:27Z" stale="2026-11-19T16:00:27Z" how="m-g"><point lat="52.5" lon="13.5" hae="0" ce="9" le="9"/><detail><takv platform="ATAK-CIV"/><contact callsign="SELF"/></detail></event>`
	otherSA  = `<event version="2.0" uid="ANDROID-other" type="a-f-G-U-C" time="2026-11-19T15:54:27Z" start="2026-11-19T15:54:27Z" stale="2026-11-19T16:00:27Z" how="m-g"><point lat="52.6" lon="13.6" hae="0" ce="9" le="9"/><detail><takv platform="ATAK-CIV"/><contact callsign="OTHER"/></detail></event>`
	ping     = `<event version="2.0" uid="takPing" type="t-x-c-t" time="2026-11-19T15:54:27Z" start="2026-11-19T15:54:27Z" stale="2026-11-19T15:55:27Z" how="h-g-i-g-o"><point lat="0" lon="0" hae="0" ce="9" le="9"/><detail/></event>`
)

func TestIngestDatagram(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	ctx := context.Background()
	localTAK.learn("ANDROID-self", "node.me")
	defer localTAK.learn("", "")

	rec := &pushRecorder{}
	if !ingestDatagram(ctx, logger, rec, "tak.mesh", []byte(meshChat)) {
		t.Fatal("mesh chat not pushed")
	}
	if c := rec.pushed[0]; c.Id != "tak.chat.m-1" || c.Chat.GetSender() != "tak.ANDROID-other" || c.Chat.Message != "hi mesh" {
		t.Fatalf("chat = %v", c)
	}
	if len(rec.pushed) != 1 {
		t.Fatalf("a GeoChat must not also make a marker: %d pushes", len(rec.pushed))
	}

	if ingestDatagram(ctx, logger, rec, "tak.mesh", []byte(selfSA)) {
		t.Fatal("the local client's own report is the node, not a track")
	}

	rec.pushed = nil
	if !ingestDatagram(ctx, logger, rec, "tak.mesh", []byte(otherSA)) {
		t.Fatal("other user's position not pushed")
	}
	if e := rec.pushed[0]; e.Id != "tak.ANDROID-other" || e.GetController().GetOrigin() != "tak.mesh" {
		t.Fatalf("track = %v", e)
	}

	if ingestDatagram(ctx, logger, rec, "tak.mesh", []byte(ping)) || ingestDatagram(ctx, logger, rec, "tak.mesh", []byte("junk")) {
		t.Fatal("pings and junk must be ignored")
	}
}

func TestMulticastSelfDropsOnlyOwnSocket(t *testing.T) {
	self := &multicastSelf{}
	own := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}
	if self.sent(own) {
		t.Fatal("dropped a datagram before the broadcaster ran")
	}
	self.setPort(40000)

	if !self.sent(own) {
		t.Error("kept a datagram from our own socket")
	}
	if self.sent(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40001}) {
		t.Error("dropped a datagram from another socket on this device, such as ATAK's")
	}
	if self.sent(&net.UDPAddr{IP: net.IPv4(203, 0, 113, 7), Port: 40000}) {
		t.Error("dropped a datagram from another device that uses the same port")
	}

	// a local, non-loopback address of this device counts as ours too
	addrs, _ := anet.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			if !self.sent(&net.UDPAddr{IP: n.IP, Port: 40000}) {
				t.Errorf("kept a datagram from our socket on %s", n.IP)
			}
			break
		}
	}

	self.setPort(0)
	if self.sent(own) {
		t.Error("still dropping after the broadcaster stopped")
	}

	var none *multicastSelf
	if none.sent(own) {
		t.Error("a nil multicastSelf dropped a datagram")
	}
}

// TestRetryEachKeepsOthersRunning: a job that fails at once, again and
// again, must not stop or restart another job.
func TestRetryEachKeepsOthersRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var sendStarts, recvFails atomic.Int32
	sendStopped := make(chan struct{})
	done := make(chan struct{})
	go func() {
		retryEach(ctx, map[string]func(context.Context) error{
			"send": func(ctx context.Context) error {
				sendStarts.Add(1)
				<-ctx.Done()
				close(sendStopped)
				return ctx.Err()
			},
			"receive": func(context.Context) error {
				return errors.New("join: no multicast interface")
			},
		}, time.Millisecond, func(name string, err error) {
			if name == "receive" {
				recvFails.Add(1)
			}
		})
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for recvFails.Load() < 20 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if recvFails.Load() < 20 {
		t.Fatalf("receive retried %d times, want 20", recvFails.Load())
	}
	select {
	case <-sendStopped:
		t.Fatal("a failing receiver stopped the sender")
	default:
	}
	if n := sendStarts.Load(); n != 1 {
		t.Fatalf("sender started %d times, want 1", n)
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("retryEach did not return after ctx ended")
	}
}
