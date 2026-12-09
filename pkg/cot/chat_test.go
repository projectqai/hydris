package cot

import (
	"encoding/xml"
	"strings"
	"testing"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

// atakGeoChat is laid out as ATAK sends a message to All Chat Rooms; the
// uid is from a message that ATAK on a device sent.
const atakGeoChat = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<event version="2.0" uid="GeoChat.ANDROID-0123456789abcdef.All Chat Rooms.b2cfbbfa-86f8-49ed-944b-99530f8dcc80" type="b-t-f" time="2026-11-19T15:54:27.000Z" start="2026-11-19T15:54:27.000Z" stale="2026-11-20T15:54:27.000Z" how="h-g-i-g-o"><point lat="52.5" lon="13.5" hae="9999999.0" ce="9999999.0" le="9999999.0"/><detail><__chat parent="RootContactGroup" groupOwner="false" messageId="b2cfbbfa-86f8-49ed-944b-99530f8dcc80" chatroom="All Chat Rooms" id="All Chat Rooms" senderCallsign="ALPHA"><chatgrp uid0="ANDROID-0123456789abcdef" uid1="All Chat Rooms" id="All Chat Rooms"/></__chat><link uid="ANDROID-0123456789abcdef" type="a-f-G-U-C" relation="p-p"/><remarks source="BAO.F.ATAK.ANDROID-0123456789abcdef" to="All Chat Rooms" time="2026-11-19T15:54:27.000Z">hydris inbound test</remarks></detail></event>`

func TestEventType(t *testing.T) {
	if got := EventType(atakGeoChat); got != "b-t-f" {
		t.Fatalf("EventType(GeoChat) = %q; the <link type=\"a-...\"> must not count", got)
	}
	if got := EventType(`<event version="2.0" uid="x" type="a-f-G-U-C"><detail/></event>`); got != "a-f-G-U-C" {
		t.Fatalf("EventType(SA) = %q", got)
	}
	if got := EventType("garbage"); got != "" {
		t.Fatalf("EventType(garbage) = %q", got)
	}
}

func TestATAKGeoChatToEntity(t *testing.T) {
	e, err := CoTChatToEntity([]byte(atakGeoChat), "tak", "tak.atak")
	if err != nil {
		t.Fatal(err)
	}
	if e.Id != "chat.b2cfbbfa-86f8-49ed-944b-99530f8dcc80" {
		t.Fatalf("id = %q", e.Id)
	}
	if e.Chat.GetSender() != "tak.ANDROID-0123456789abcdef" || e.Chat.To != nil {
		t.Fatalf("sender %q to %v", e.Chat.GetSender(), e.Chat.To)
	}
	if e.Chat.Message != "hydris inbound test" || e.GetLabel() != "ALPHA" {
		t.Fatalf("message %q label %q", e.Chat.Message, e.GetLabel())
	}
}

func TestSafeID(t *testing.T) {
	if got := SafeID("GeoChat.A.All Chat Rooms.x/y"); got != "GeoChat.A.All_Chat_Rooms.x_y" {
		t.Fatalf("SafeID = %q", got)
	}
}

// TestEntityToChatCoTForATAK checks what ATAK's ChatMessageParser needs:
// __chat chatroom (read without a null check), id and messageId, chatgrp,
// and remarks sourceID naming the sender.
func TestEntityToChatCoTForATAK(t *testing.T) {
	for _, tc := range []struct {
		name, id, to, room, msgID string
	}{
		{"broadcast", "hydris.chat.node1.123", "", AllChatRooms, "node1.123"},
		{"direct", "hydris.chat.node1.124", "ANDROID-2", "ANDROID-2", "node1.124"},
		{"relayed from TAK", "tak.chat.b2cf-99", "", AllChatRooms, "b2cf-99"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &pb.Entity{Id: tc.id, Label: proto.String("Galaxy S25"), Chat: &pb.ChatComponent{Sender: proto.String("ANDROID-1"), Message: "hi"}}
			if tc.to != "" {
				e.Chat.To = proto.String(tc.to)
			}
			b, err := EntityToChatCoT(e)
			if err != nil {
				t.Fatal(err)
			}
			var ev Event
			if err := xml.Unmarshal(b, &ev); err != nil {
				t.Fatal(err)
			}
			c := ev.Detail.Chat
			if c == nil || c.Chatroom != tc.room || c.ID != tc.room || c.MessageID != tc.msgID {
				t.Fatalf("__chat = %+v", c)
			}
			if c.ChatGroup.UID0 != "ANDROID-1" || c.ChatGroup.UID1 != tc.room || c.ChatGroup.ID != tc.room {
				t.Fatalf("chatgrp = %+v", c.ChatGroup)
			}
			if r := ev.Detail.Remarks; r == nil || r.SourceID != "ANDROID-1" || r.To != tc.room || r.Text != "hi" {
				t.Fatalf("remarks = %+v", r)
			}
			if want := "GeoChat.ANDROID-1." + tc.room + "." + tc.msgID; ev.UID != want {
				t.Fatalf("uid = %q, want %q", ev.UID, want)
			}
			if !strings.Contains(string(b), `chatroom="`+tc.room+`"`) {
				t.Fatalf("chatroom attribute missing:\n%s", b)
			}
		})
	}
}
