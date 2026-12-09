package view

import (
	"net"
	"strings"
	"sync"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// The TAK client on this device (ATAK on the same phone) and the local node
// are one and the same: the phone. ATAK reports itself under its own uid
// (e.g. ANDROID-0123456789abcdef), hydris under the node's entity id. Unmapped,
// each side shows the phone twice, and other TAK users see two identities.
//
// So the uid the local client reports for itself is mapped to the node:
// inbound, its self report is not a track of its own and chat from or to it is
// the node's; outbound, the node goes to every TAK peer under that uid.

type takIdentity struct {
	mu     sync.RWMutex
	uid    string // the local TAK client's own uid, as it sends it
	nodeID string // the local node's entity id
}

var localTAK takIdentity

// learn records uid as the local client's own. It reports whether that is new.
func (m *takIdentity) learn(uid, nodeID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.uid == uid && m.nodeID == nodeID {
		return false
	}
	m.uid, m.nodeID = uid, nodeID
	return true
}

func (m *takIdentity) get() (uid, nodeID string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.uid, m.nodeID
}

// fromTAK maps an inbound entity id ("tak."+uid) to the node if it is the
// local client's.
func (m *takIdentity) fromTAK(entityID string) string {
	uid, nodeID := m.get()
	if uid != "" && entityID == "tak."+uid {
		return nodeID
	}
	return entityID
}

// toTAK maps the node's entity id to the local client's uid for outbound CoT.
func (m *takIdentity) toTAK(entityID string) string {
	uid, nodeID := m.get()
	if uid != "" && entityID == nodeID {
		return uid
	}
	return entityID
}

// chatToTAK maps a chat sender or recipient to the uid TAK knows it by: the
// node is the local client, and a TAK user's entity ("tak."+uid) is its uid.
func (m *takIdentity) chatToTAK(entityID string) string {
	return strings.TrimPrefix(m.toTAK(entityID), "tak.")
}

// outbound returns the entity as TAK peers should see it: the node under the
// local client's uid, TAK tracks under their own uids, and chat senders and
// recipients as TAK uids.
// The entity is copied only when something changes.
func (m *takIdentity) outbound(e *pb.Entity) *pb.Entity {
	id := m.toTAK(e.Id)
	// A track learned from TAK goes back out under its TAK uid, so TAK
	// clients that also hear it directly see one contact, not two.
	if e.GetController().GetId() == "tak" {
		id = strings.TrimPrefix(id, "tak.")
	}
	var sender, to string
	if e.Chat != nil {
		sender, to = m.chatToTAK(e.Chat.GetSender()), m.chatToTAK(e.Chat.GetTo())
	}
	if id == e.Id && (e.Chat == nil || (sender == e.Chat.GetSender() && to == e.Chat.GetTo())) {
		return e
	}
	c := proto.Clone(e).(*pb.Entity)
	c.Id = id
	if c.Chat != nil {
		if c.Chat.Sender != nil {
			c.Chat.Sender = &sender
		}
		if c.Chat.To != nil {
			c.Chat.To = &to
		}
	}
	return c
}

// isSelfReport tells whether an inbound CoT is a TAK client reporting itself:
// only a client's own position report carries its <takv> version detail.
func isSelfReport(data string) bool {
	return strings.Contains(data, "<takv")
}

// isLocalTAKClient tells whether a client of the tcp_server serverID is the
// TAK client on this device: one on loopback of the server handed to ATAK.
// Loopback alone is not enough: a client behind a tunnel (adb forward,
// ssh -L, socat) connects from loopback too, and taking it for this device
// would hide it and send the node out under its uid.
func isLocalTAKClient(serverID string, addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return serverID == atakServerID && ok && tcp.IP.IsLoopback()
}
