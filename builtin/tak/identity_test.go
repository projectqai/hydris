package view

import (
	"net"
	"strings"
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

func TestTAKIdentity(t *testing.T) {
	var m takIdentity
	node := &pb.Entity{Id: "node.abc", Geo: &pb.GeoSpatialComponent{Latitude: 1, Longitude: 2}}

	// unmapped: nothing changes
	if got := m.outbound(node); got != node {
		t.Fatal("unmapped node must pass through unchanged")
	}
	if got := m.fromTAK("tak.ANDROID-1"); got != "tak.ANDROID-1" {
		t.Fatalf("unmapped fromTAK = %q", got)
	}

	if !m.learn("ANDROID-1", "node.abc") {
		t.Fatal("first learn must report new")
	}
	if m.learn("ANDROID-1", "node.abc") {
		t.Fatal("same learn must not report new")
	}

	out := m.outbound(node)
	if out.Id != "ANDROID-1" || node.Id != "node.abc" {
		t.Fatalf("outbound id = %q, original %q", out.Id, node.Id)
	}
	// entityToCoTBytes maps through the package's identity
	localTAK.learn("ANDROID-1", "node.abc")
	defer localTAK.learn("", "")
	cotXML, err := entityToCoTBytes(&pb.EntityChangeEvent{Entity: node})
	if err != nil || !strings.Contains(string(cotXML), `uid="ANDROID-1"`) {
		t.Fatalf("node CoT lacks the TAK uid: %s, %v", cotXML, err)
	}

	other := &pb.Entity{Id: "hydris.thing"}
	if m.outbound(other) != other {
		t.Fatal("other entities must pass through unchanged")
	}
	track := &pb.Entity{Id: "tak.ANDROID-2", Controller: &pb.Controller{Id: proto.String("tak")}}
	if got := m.outbound(track); got.Id != "ANDROID-2" || track.Id != "tak.ANDROID-2" {
		t.Fatalf("TAK track out as %q (original %q), want its TAK uid", got.Id, track.Id)
	}

	chat := &pb.Entity{Id: "chat.1", Chat: &pb.ChatComponent{Sender: proto.String("node.abc"), To: proto.String("tak.ANDROID-2"), Message: "hi"}}
	c := m.outbound(chat)
	if c.Chat.GetSender() != "ANDROID-1" || chat.Chat.GetSender() != "node.abc" {
		t.Fatalf("chat sender = %q, original %q", c.Chat.GetSender(), chat.Chat.GetSender())
	}
	if c.Chat.GetTo() != "ANDROID-2" {
		t.Fatalf("chat to another TAK user = %q, want its bare uid", c.Chat.GetTo())
	}

	// chat between others: TAK users by their uids, the rest untouched
	relay := &pb.Entity{Id: "tak.msg", Chat: &pb.ChatComponent{Sender: proto.String("tak.ANDROID-2"), Message: "yo"}}
	if r := m.outbound(relay); r.Chat.GetSender() != "ANDROID-2" || r.Id != "tak.msg" {
		t.Fatalf("relayed chat = %q / %q", r.Chat.GetSender(), r.Id)
	}

	if got := m.fromTAK("tak.ANDROID-1"); got != "node.abc" {
		t.Fatalf("fromTAK = %q", got)
	}
}

func TestIsSelfReport(t *testing.T) {
	self := `<event uid="ANDROID-1" type="a-f-G-U-C"><detail><takv os="37" platform="ATAK-CIV"/><contact endpoint="*:-1:stcp" callsign="ALPHA"/></detail></event>`
	marker := `<event uid="m-1" type="a-h-G"><detail><contact callsign="enemy"/></detail></event>`
	if !isSelfReport(self) || isSelfReport(marker) {
		t.Fatal("isSelfReport misclassified")
	}
}

func TestIsLocalTAKClient(t *testing.T) {
	lo := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 40000}
	lan := &net.TCPAddr{IP: net.IPv4(192, 168, 1, 7), Port: 40000}
	for _, c := range []struct {
		server string
		addr   net.Addr
		want   bool
	}{
		{atakServerID, lo, true},
		{atakServerID, lan, false},
		// a server the user added: loopback there may be a tunnel
		{"tak.user", lo, false},
		{"tak.user", lan, false},
	} {
		if got := isLocalTAKClient(c.server, c.addr); got != c.want {
			t.Errorf("isLocalTAKClient(%q, %v) = %v, want %v", c.server, c.addr, got, c.want)
		}
	}
}
