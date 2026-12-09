package view

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/projectqai/hydris/builtin"
	"github.com/projectqai/hydris/hal"
	"github.com/projectqai/hydris/pkg/cot"
	pb "github.com/projectqai/proto/go"
	"github.com/wlynxg/anet"
	"golang.org/x/net/ipv4"
	"google.golang.org/protobuf/proto"
)

// ATAK's mesh: position reports and everything else on the SA group, All Chat
// Rooms on the chat group.
const (
	meshSAGroup   = "239.2.3.1:6969"
	meshChatGroup = "224.10.10.1:17012"
	// interfaces come and go (Wi-Fi reconnects), so groups are joined again
	meshRejoinInterval = 30 * time.Second
)

// ingestDatagram pushes the CoT event in one datagram (UDP, multicast) from
// the link linkID. It reports whether an entity was pushed.
func ingestDatagram(ctx context.Context, logger *slog.Logger, client pb.WorldServiceClient, linkID string, data []byte) bool {
	s := string(data)
	switch {
	case cot.IsChatCoT(s):
		e, err := cot.CoTChatToEntity(data, "tak", linkID)
		if err != nil {
			logger.Error("Error parsing GeoChat CoT", "link", linkID, "error", err)
			return false
		}
		if e == nil {
			return false
		}
		e.Routing = &pb.Routing{Channels: []*pb.Channel{{}}}
		e.Id = "tak." + e.Id
		if e.Chat.Sender != nil {
			e.Chat.Sender = proto.String(localTAK.fromTAK(*e.Chat.Sender))
		}
		if e.Chat.To != nil {
			e.Chat.To = proto.String(localTAK.fromTAK(*e.Chat.To))
		}
		if _, err := client.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{e}}); err != nil {
			logger.Error("Error pushing chat entity", "entityID", e.Id, "error", err)
			return false
		}
		logger.Info("Pushed chat entity", "link", linkID, "entityID", e.Id)
		return true

	case strings.HasPrefix(cot.EventType(s), "a-"):
		e, err := cot.CoTToEntity(data, "tak", linkID)
		if err != nil {
			logger.Error("Error parsing CoT", "link", linkID, "error", err)
			return false
		}
		// the TAK client on this device reporting itself: that is the node
		if uid, _ := localTAK.get(); uid != "" && e.Id == uid {
			return false
		}
		e.Routing = &pb.Routing{Channels: []*pb.Channel{{}}}
		e.Id = "tak." + e.Id
		cot.SetControllerOrigin(e, linkID)
		if _, err := client.Push(ctx, &pb.EntityChangeRequest{Changes: []*pb.Entity{e}}); err != nil {
			logger.Error("Error pushing entity", "entityID", e.Id, "error", err)
			return false
		}
		logger.Debug("Pushed entity", "link", linkID, "entityID", e.Id)
		return true
	}
	return false
}

func pushReceivedMetric(ctx context.Context, client pb.WorldServiceClient, linkID string, n uint64) {
	_, _ = client.Push(ctx, &pb.EntityChangeRequest{
		Changes: []*pb.Entity{{
			Id: linkID,
			Metric: &pb.MetricComponent{Metrics: []*pb.Metric{
				{Kind: pb.MetricKind_MetricKindCount.Enum(), Unit: pb.MetricUnit_MetricUnitCount, Label: proto.String("entities received"), Id: proto.Uint32(2), Val: &pb.Metric_Uint64{Uint64: n}},
			}},
		}},
	})
}

// runMulticastReceiver receives CoT on the given multicast groups until ctx
// ends, on every interface that can.
func runMulticastReceiver(ctx context.Context, logger *slog.Logger, linkID string, groups []string, self *multicastSelf) error {
	// Android drops multicast to apps that do not hold Wi-Fi's multicast lock.
	if hal.P.MulticastLock != nil {
		release := hal.P.MulticastLock()
		defer release()
	}

	grpcConn, err := builtin.BuiltinClientConn("tak")
	if err != nil {
		return err
	}
	defer func() { _ = grpcConn.Close() }()
	client := pb.NewWorldServiceClient(grpcConn)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	var received atomic.Uint64
	errs := make(chan error, len(groups))
	for _, g := range groups {
		addr, err := net.ResolveUDPAddr("udp4", g)
		if err != nil {
			return fmt.Errorf("multicast group %q: %w", g, err)
		}
		if !addr.IP.IsMulticast() {
			return fmt.Errorf("%q is no multicast group", g)
		}
		conn, err := listenShared(ctx, addr.Port)
		if err != nil {
			return fmt.Errorf("listen %s: %w", g, err)
		}
		defer func() { _ = conn.Close() }()

		pc := ipv4.NewPacketConn(conn)
		n := joinAll(pc, addr.IP)
		if len(n) == 0 {
			return fmt.Errorf("join %s: no multicast interface", g)
		}
		logger.Info("Multicast receive started", "entityID", linkID, "group", g, "interfaces", n)

		go func() {
			ticker := time.NewTicker(meshRejoinInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					joinAll(pc, addr.IP)
				}
			}
		}()

		go func() {
			buf := make([]byte, 65535)
			for {
				n, _, src, err := pc.ReadFrom(buf)
				if err != nil {
					errs <- fmt.Errorf("read %s: %w", g, err)
					return
				}
				if self.sent(src) {
					continue
				}
				if verbose {
					logger.Debug("Received multicast datagram", "group", g, "from", src, "data", string(buf[:n]))
				}
				if ingestDatagram(ctx, logger, client, linkID, buf[:n]) {
					pushReceivedMetric(ctx, client, linkID, received.Add(1))
				}
			}
		}()
	}

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-errs:
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
}

// multicastSelf recognizes datagrams hydris itself sent to the mesh, which
// come back through multicast loopback: they leave the broadcaster's socket,
// so they carry its port and one of this device's addresses. A TAK client on
// this device sends from a socket of its own.
type multicastSelf struct {
	port atomic.Int32
}

func (s *multicastSelf) setPort(p int) { s.port.Store(int32(p)) }

// sent tells whether src is the broadcaster's socket.
func (s *multicastSelf) sent(src net.Addr) bool {
	u, ok := src.(*net.UDPAddr)
	if !ok || s == nil {
		return false
	}
	if p := s.port.Load(); p == 0 || int(p) != u.Port {
		return false
	}
	return isLocalIP(u.IP)
}

// isLocalIP tells whether ip is an address of this device. Interfaces are
// listed with anet for the reason joinAll gives.
func isLocalIP(ip net.IP) bool {
	if ip.IsLoopback() {
		return true
	}
	addrs, err := anet.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// joinAll joins group on every up, multicast-capable interface. Joining one
// already joined fails harmlessly. It returns the interfaces joined.
//
// Interfaces are listed with anet: Android 11+ denies apps the netlink query
// behind net.Interfaces (RTM_GETLINK), and no permission lifts that; anet
// builds the list from the address query apps may still make. Should even
// that fail, it joins on the interface the kernel routes the group to.
func joinAll(pc *ipv4.PacketConn, group net.IP) []string {
	joined := joinEach(pc, group)
	if len(joined) == 0 {
		if err := pc.JoinGroup(nil, &net.UDPAddr{IP: group}); err == nil || strings.Contains(err.Error(), "address already in use") {
			joined = []string{"(default)"}
		}
	}
	return joined
}

func joinEach(pc *ipv4.PacketConn, group net.IP) []string {
	ifaces, err := anet.Interfaces()
	if err != nil {
		return nil
	}
	var joined []string
	for i := range ifaces {
		ifi := ifaces[i]
		if ifi.Flags&net.FlagUp == 0 || ifi.Flags&net.FlagMulticast == 0 {
			continue
		}
		err := pc.JoinGroup(&ifi, &net.UDPAddr{IP: group})
		// a join repeated by the periodic rejoin fails with EADDRINUSE
		if err == nil || strings.Contains(err.Error(), "address already in use") {
			joined = append(joined, ifi.Name)
		}
	}
	return joined
}
