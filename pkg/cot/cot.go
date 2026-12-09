package cot

import (
	"encoding/xml"
	"fmt"
	"strings"
	"time"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// see https://github.com/deptofdefense/AndroidTacticalAssaultKit-CIV/tree/22d11cba15dd5cfe385c0d0790670bc7e9ab7df4/takcot/mitre

// CoT XML message structures
type Event struct {
	XMLName xml.Name `xml:"event"`
	Version string   `xml:"version,attr"`
	Type    string   `xml:"type,attr"`
	How     string   `xml:"how,attr"`
	UID     string   `xml:"uid,attr"`
	Time    string   `xml:"time,attr"`
	Start   string   `xml:"start,attr"`
	Stale   string   `xml:"stale,attr"`
	Point   Point    `xml:"point"`
	Detail  Detail   `xml:"detail"`
}

type Point struct {
	Lat float64 `xml:"lat,attr"`
	Lon float64 `xml:"lon,attr"`
	Hae float64 `xml:"hae,attr"`
	CE  float64 `xml:"ce,attr"`
	LE  float64 `xml:"le,attr"`
}

type Detail struct {
	Contact      Contact      `xml:"contact"`
	Group        Group        `xml:"group"`
	Milsym       *Milsym      `xml:"__milsym,omitempty"`
	Links        []Link       `xml:"link,omitempty"`
	ForceDelete  *ForceDelete `xml:"__forcedelete,omitempty"`
	Chat         *ChatDetail  `xml:"__chat,omitempty"`
	Remarks      *Remarks     `xml:"remarks,omitempty"`
	Shape        *Shape       `xml:"shape,omitempty"`
	StrokeColor  *ColorAttr   `xml:"strokeColor,omitempty"`
	StrokeStyle  *StrokeStyle `xml:"strokeStyle,omitempty"`
	FillColor    *ColorAttr   `xml:"fillColor,omitempty"`
	StrokeWeight *WeightAttr  `xml:"strokeWeight,omitempty"`
}

// ChatDetail is ATAK's GeoChat detail. ATAK's ChatMessageParser reads
// chatroom without a null check, and takes the conversation from id and the
// message identity from messageId, so all three must be set.
type ChatDetail struct {
	XMLName        xml.Name  `xml:"__chat"`
	Parent         string    `xml:"parent,attr,omitempty"`
	GroupOwner     string    `xml:"groupOwner,attr,omitempty"`
	MessageID      string    `xml:"messageId,attr,omitempty"`
	Chatroom       string    `xml:"chatroom,attr"`
	ID             string    `xml:"id,attr"`
	SenderCallsign string    `xml:"senderCallsign,attr,omitempty"`
	ChatGroup      ChatGroup `xml:"chatgrp"`
}

type ChatGroup struct {
	UID0 string `xml:"uid0,attr"`         // sender UID
	UID1 string `xml:"uid1,attr"`         // recipient UID or room name
	ID   string `xml:"id,attr,omitempty"` // conversation id
}

// AllChatRooms is ATAK's broadcast chat room.
const AllChatRooms = "All Chat Rooms"

type Remarks struct {
	XMLName xml.Name `xml:"remarks"`
	Source  string   `xml:"source,attr,omitempty"`
	// SourceID is the sender's uid; ATAK prefers it over the event uid.
	SourceID string `xml:"sourceID,attr,omitempty"`
	To       string `xml:"to,attr,omitempty"`
	Time     string `xml:"time,attr,omitempty"`
	Text     string `xml:",chardata"`
}

type ForceDelete struct {
	XMLName xml.Name `xml:"__forcedelete"`
}

type Link struct {
	UID      string `xml:"uid,attr,omitempty"`
	Type     string `xml:"type,attr,omitempty"`
	Relation string `xml:"relation,attr,omitempty"`
	Point    string `xml:"point,attr,omitempty"`
}

type Shape struct {
	Ellipse *Ellipse `xml:"ellipse,omitempty"`
}

type Ellipse struct {
	Major float64 `xml:"major,attr"`
	Minor float64 `xml:"minor,attr"`
	Angle float64 `xml:"angle,attr"`
}

// StrokeStyle is the ATAK line style detail. Values are "solid", "dashed",
// "dotted" or "outlined"; see StrokeFillDetailHandler in
// AndroidTacticalAssaultKit-CIV, which only reads the "value" attribute.
type StrokeStyle struct {
	Value string `xml:"value,attr"`
}

type ColorAttr struct {
	Value int64 `xml:"value,attr"`
}

type WeightAttr struct {
	Value float64 `xml:"value,attr"`
}

type Contact struct {
	Callsign string `xml:"callsign,attr"`
}

type Group struct {
	Name string `xml:"name,attr"`
	Role string `xml:"role,attr"`
}

type Milsym struct {
	ID string `xml:"id,attr"`
}

// CoTToEntity converts a CoT XML event to a Hydris entity
func CoTToEntity(cotXML []byte, controllerName string, trackerID string) (*pb.Entity, error) {
	var event Event
	if err := xml.Unmarshal(cotXML, &event); err != nil {
		return nil, fmt.Errorf("failed to unmarshal CoT XML: %w", err)
	}

	// Get callsign from contact detail
	callsign := event.Detail.Contact.Callsign
	if callsign == "" {
		callsign = event.UID
	}

	// Convert CoT type to SIDC
	sidc := cotTypeToSIDC(event.Type)

	hae := event.Point.Hae
	entity := &pb.Entity{
		Id:    event.UID,
		Label: &callsign,
		Geo: &pb.GeoSpatialComponent{
			Latitude:  event.Point.Lat,
			Longitude: event.Point.Lon,
			Altitude:  &hae,
		},
		Symbol: &pb.SymbolComponent{
			MilStd2525C: sidc,
		},
		Controller: &pb.Controller{
			Id: &controllerName,
		},
		Track: &pb.TrackComponent{
			Tracker: &trackerID,
		},
	}

	return entity, nil
}

func cotTypeToSIDC(cotType string) string {
	// Parse CoT type format: a-[affiliation]-[dimension]-...
	parts := strings.Split(cotType, "-")
	if len(parts) < 3 {
		return "SUGP----------*"
	}

	// Map affiliation
	affiliation := "U"
	if len(parts) > 1 {
		switch parts[1] {
		case "f":
			affiliation = "F"
		case "h":
			affiliation = "H"
		case "n":
			affiliation = "N"
		case "u":
			affiliation = "U"
		}
	}

	// Map dimension
	dimension := "G"
	if len(parts) > 2 {
		switch parts[2] {
		case "P":
			dimension = "P"
		case "A":
			dimension = "A"
		case "G":
			dimension = "G"
		case "S":
			dimension = "S"
		case "U":
			dimension = "U"
		}
	}

	// Build basic SIDC: S[affiliation][dimension][status]----------
	// Status defaults to P (Present)
	return fmt.Sprintf("S%s%sP----------*", affiliation, dimension)
}

// EntityToCoT converts a Hydris entity to a CoT XML event.
func EntityToCoT(entity *pb.Entity) ([]byte, error) {
	expired := entity.Lifetime != nil && entity.Lifetime.Until != nil &&
		!entity.Lifetime.Until.AsTime().After(time.Now())

	if entity.Geo == nil && !expired {
		return nil, nil
	}
	// An entity that is only a shape (no symbol) is drawn as that shape; a
	// marker would be a meaningless "unknown ground" pin on top of it.
	if entity.Symbol == nil && entity.GetShape().GetGeometry().GetPlanar() != nil && !expired {
		return nil, nil
	}

	geo := entity.Geo
	if geo == nil {
		geo = &pb.GeoSpatialComponent{}
	}

	callsign := entity.Id
	if entity.Label != nil && *entity.Label != "" {
		callsign = *entity.Label
	}

	cotType := "a-u-G"
	var milsym *Milsym
	if entity.Symbol != nil && entity.Symbol.GetMilStd2525C() != "" {
		sidc := entity.Symbol.GetMilStd2525C()
		cotType = sidcToCoTType(sidc)
		milsym = &Milsym{ID: padSIDC(sidc)}
	}

	now := time.Now().UTC()
	startTime := now
	staleTime := now.Add(10 * 365 * 24 * time.Hour).Format(time.RFC3339)

	if entity.Lifetime != nil {
		if entity.Lifetime.From != nil {
			startTime = entity.Lifetime.From.AsTime()
		}
		if entity.Lifetime.Until != nil {
			staleTime = entity.Lifetime.Until.AsTime().Format(time.RFC3339)
		}
	}

	if expired {
		startTime = now
		staleTime = now.Add(-time.Minute).Format(time.RFC3339)
	}

	altitude := 0.0
	if geo.Altitude != nil {
		altitude = *geo.Altitude
	}

	event := Event{
		Version: "2.0",
		Type:    cotType,
		How:     "h-g-i-g-o",
		UID:     entity.Id,
		Time:    now.Format(time.RFC3339),
		Start:   startTime.Format(time.RFC3339),
		Stale:   staleTime,
		Point: Point{
			Lat: geo.Latitude,
			Lon: geo.Longitude,
			Hae: altitude,
			CE:  9999999.0,
			LE:  9999999.0,
		},
		Detail: Detail{
			Contact: Contact{Callsign: callsign},
			Group:   Group{Name: "Hydris", Role: "Entity"},
			Milsym:  milsym,
			Links:   detectorLinks(entity),
			Remarks: remarksFor(entity),
		},
	}

	// Marshal to XML
	xmlData, err := xml.MarshalIndent(event, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to marshal XML: %w", err)
	}

	// Add newline separator for ATAK (no XML header for streaming)
	fullXML := []byte(string(xmlData) + "\n")
	return fullXML, nil
}

// EntityDeleteCoT generates a t-x-d-d CoT event that tells TAK clients
// to remove the entity from the map.
func EntityDeleteCoT(entity *pb.Entity) ([]byte, error) {
	now := time.Now().UTC().Format(time.RFC3339)

	xmlData, err := xml.MarshalIndent(deleteEvent(entity.Id, now), "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to marshal XML: %w", err)
	}

	return append(xmlData, '\n'), nil
}

func deleteEvent(uid, now string) Event {
	return Event{
		Version: "2.0",
		Type:    "t-x-d-d",
		How:     "h-g-i-g-o",
		UID:     uid + "-delete",
		Time:    now,
		Start:   now,
		Stale:   now,
		Point: Point{
			CE: 9999999.0,
			LE: 9999999.0,
		},
		Detail: Detail{
			Links: []Link{{
				UID:      uid,
				Type:     "none",
				Relation: "none",
			}},
			ForceDelete: &ForceDelete{},
		},
	}
}

// sidcToCoTType derives a CoT atom type from a MIL-STD-2525C warfighting
// SIDC, as the TAK type tree mirrors it: a-<affiliation>-<dimension>, then
// one level per function ID character. SHGPEXN--- is a-h-G-E-X-N.
func sidcToCoTType(sidc string) string {
	if len(sidc) < 3 {
		return "a-u-G"
	}

	sidc = strings.ToUpper(sidc)

	affiliation := "u"
	switch sidc[1] {
	case 'F', 'H', 'N', 'U', 'P', 'A', 'S', 'J', 'K':
		affiliation = strings.ToLower(sidc[1:2])
	case 'D', 'M': // exercise friend, exercise assumed friend
		affiliation = "f"
	case 'L': // exercise neutral
		affiliation = "n"
	case 'G', 'W': // exercise pending, exercise unknown
		affiliation = "u"
	}

	dimension := "G"
	switch sidc[2] {
	case 'P', 'A', 'G', 'S', 'U', 'F':
		dimension = sidc[2:3]
	}

	cotType := "a-" + affiliation + "-" + dimension
	// Only warfighting symbols (scheme S) mirror the type tree; the function
	// ID is positions 5-10, padded with '-' (or '*').
	if sidc[0] != 'S' || len(sidc) < 5 {
		return cotType
	}
	end := min(len(sidc), 10)
	for _, c := range sidc[4:end] {
		if c == '-' || c == '*' {
			break
		}
		cotType += "-" + string(c)
	}
	return cotType
}

func padSIDC(sidc string) string {
	const sidcLength = 15
	if len(sidc) >= sidcLength {
		return sidc[:sidcLength]
	}
	return sidc + strings.Repeat("*", sidcLength-len(sidc))
}

// CoTChatToEntity converts a GeoChat CoT XML event to a Hydris chat entity.
func CoTChatToEntity(cotXML []byte, controllerName string, trackerID string) (*pb.Entity, error) {
	var event Event
	if err := xml.Unmarshal(cotXML, &event); err != nil {
		return nil, fmt.Errorf("failed to unmarshal CoT XML: %w", err)
	}

	if event.Detail.Remarks == nil || event.Detail.Remarks.Text == "" {
		return nil, nil
	}

	callsign := event.Detail.Contact.Callsign
	if callsign == "" && event.Detail.Chat != nil {
		callsign = event.Detail.Chat.SenderCallsign
	}
	if callsign == "" {
		callsign = event.UID
	}

	var senderUID, to *string
	if event.Detail.Chat != nil {
		if uid0 := event.Detail.Chat.ChatGroup.UID0; uid0 != "" {
			s := "tak." + uid0
			senderUID = &s
		}
		if uid1 := event.Detail.Chat.ChatGroup.UID1; uid1 != "" && uid1 != AllChatRooms {
			t := "tak." + uid1
			to = &t
		}
	}

	now := time.Now()
	fromTime := now
	if t, err := time.Parse(time.RFC3339, event.Time); err == nil {
		fromTime = t
	}
	untilTime := fromTime.Add(3 * time.Hour)
	if t, err := time.Parse(time.RFC3339, event.Stale); err == nil {
		untilTime = t
	}

	hae := event.Point.Hae
	entity := &pb.Entity{
		Id:    chatEntityID(event),
		Label: &callsign,
		Controller: &pb.Controller{
			Id:     &controllerName,
			Origin: &trackerID,
		},
		Track: &pb.TrackComponent{
			Tracker: &trackerID,
		},
		Geo: &pb.GeoSpatialComponent{
			Latitude:  event.Point.Lat,
			Longitude: event.Point.Lon,
			Altitude:  &hae,
		},
		Chat: &pb.ChatComponent{
			Sender:  senderUID,
			To:      to,
			Message: event.Detail.Remarks.Text,
		},
		Lifetime: &pb.Lifetime{
			From:  timestamppb.New(fromTime),
			Until: timestamppb.New(untilTime),
			Fresh: timestamppb.New(now),
		},
	}

	return entity, nil
}

// EntityToChatCoT converts a Hydris chat entity to a GeoChat CoT XML event.
func EntityToChatCoT(entity *pb.Entity) ([]byte, error) {
	if entity.Chat == nil {
		return nil, nil
	}

	callsign := entity.Id
	if entity.Label != nil && *entity.Label != "" {
		callsign = *entity.Label
	}

	now := time.Now().UTC()
	startTime := now
	staleTime := now.Add(3 * time.Hour)

	if entity.Lifetime != nil {
		if entity.Lifetime.From != nil {
			startTime = entity.Lifetime.From.AsTime()
		}
		if entity.Lifetime.Until != nil {
			staleTime = entity.Lifetime.Until.AsTime()
		}
	}

	senderUID := entity.Id
	if entity.Chat.Sender != nil {
		senderUID = *entity.Chat.Sender
	}
	recipientUID := AllChatRooms
	if entity.Chat.To != nil && *entity.Chat.To != "" {
		recipientUID = *entity.Chat.To
	}
	// A message that came from TAK ("[<controller>.]chat.<id>") keeps its
	// id, so TAK peers see one message.
	messageID := entity.Id
	if strings.HasPrefix(messageID, chatIDPrefix) {
		messageID = messageID[len(chatIDPrefix):]
	} else if i := strings.Index(messageID, "."+chatIDPrefix); i >= 0 {
		messageID = messageID[i+1+len(chatIDPrefix):]
	}

	var lat, lon, hae float64
	if entity.Geo != nil {
		lat = entity.Geo.Latitude
		lon = entity.Geo.Longitude
		if entity.Geo.Altitude != nil {
			hae = *entity.Geo.Altitude
		}
	}

	event := Event{
		Version: "2.0",
		Type:    "b-t-f",
		How:     "h-g-i-g-o",
		// ATAK's own layout, which its parser falls back to
		UID:   "GeoChat." + senderUID + "." + recipientUID + "." + messageID,
		Time:  now.Format(time.RFC3339),
		Start: startTime.Format(time.RFC3339),
		Stale: staleTime.Format(time.RFC3339),
		Point: Point{
			Lat: lat,
			Lon: lon,
			Hae: hae,
			CE:  9999999.0,
			LE:  9999999.0,
		},
		Detail: Detail{
			Contact: Contact{Callsign: callsign},
			Chat: &ChatDetail{
				Parent:         "RootContactGroup",
				GroupOwner:     "false",
				MessageID:      messageID,
				Chatroom:       recipientUID,
				ID:             recipientUID,
				SenderCallsign: callsign,
				ChatGroup: ChatGroup{
					UID0: senderUID,
					UID1: recipientUID,
					ID:   recipientUID,
				},
			},
			Links: []Link{{UID: senderUID, Type: "a-f-G-U-C", Relation: "p-p"}},
			Remarks: &Remarks{
				Source:   senderUID,
				SourceID: senderUID,
				To:       recipientUID,
				Time:     startTime.Format(time.RFC3339),
				Text:     entity.Chat.Message,
			},
		},
	}

	xmlData, err := xml.MarshalIndent(event, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to marshal chat XML: %w", err)
	}

	return append(xmlData, '\n'), nil
}

// chatIDPrefix marks chat entities made from TAK messages; the rest of the id
// is the message's own id.
const chatIDPrefix = "chat."

// chatEntityID names a TAK chat message by its messageId. Its event uid
// ("GeoChat.<sender>.All Chat Rooms.<id>") is no entity id: it has spaces.
func chatEntityID(event Event) string {
	if event.Detail.Chat != nil && event.Detail.Chat.MessageID != "" {
		return chatIDPrefix + SafeID(event.Detail.Chat.MessageID)
	}
	return SafeID(event.UID)
}

// SafeID replaces what an entity id may not hold (anything but letters,
// digits and -_.~@:) with '_'.
func SafeID(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case strings.ContainsRune("-_.~@:", r):
			return r
		}
		return '_'
	}, s)
}

// EventType returns the type of the first CoT event in data. Unlike a search
// for `type="a-`, it is not fooled by a detail's type, such as the
// <link type="a-f-G-U-C"> in every GeoChat.
func EventType(data string) string {
	i := strings.Index(data, "<event")
	if i < 0 {
		return ""
	}
	end := strings.Index(data[i:], ">")
	if end < 0 {
		return ""
	}
	tag := data[i : i+end]
	j := strings.Index(tag, ` type="`)
	if j < 0 {
		return ""
	}
	rest := tag[j+len(` type="`):]
	if k := strings.IndexByte(rest, '"'); k >= 0 {
		return rest[:k]
	}
	return ""
}

// IsChatCoT returns true if the CoT XML data contains a GeoChat message.
func IsChatCoT(data string) bool {
	return strings.Contains(data, "<__chat") || strings.Contains(data, `type="b-t-f"`)
}

// EntityToShapeCoT converts a Hydris entity with a GeoShapeComponent to CoT
// shape XML. Geometry collections are flattened to one CoT event per leaf
// geometry, concatenated. Shape events live in the "<entity id>.shape" UID
// namespace so they don't collide with the entity's own marker event.
func EntityToShapeCoT(entity *pb.Entity) ([]byte, error) {
	if entity.Shape == nil || entity.Shape.Geometry == nil || entity.Shape.Geometry.Planar == nil {
		return nil, nil
	}

	callsign := entity.Id
	if entity.Label != nil && *entity.Label != "" {
		callsign = *entity.Label
	}

	now := time.Now().UTC()
	staleTime := now.Add(10 * 365 * 24 * time.Hour)
	if entity.Lifetime != nil && entity.Lifetime.Until != nil {
		staleTime = entity.Lifetime.Until.AsTime()
	}

	assocLinks := detectorLinks(entity)
	deco := shapeDecor{remarks: remarksFor(entity)}
	if rgb, ok := affiliationColor(affiliation(entity)); ok {
		deco.stroke = &ColorAttr{Value: argb(0xFF, rgb)}
		deco.fill = &ColorAttr{Value: argb(shapeFillAlpha, rgb)}
	}

	var out []byte
	for _, item := range flattenPlanar(shapeUIDBase(entity), entity.Shape.Geometry.Planar) {
		xmlData, err := marshalPlanarCoT(item, callsign, now, staleTime, assocLinks, deco)
		if err != nil {
			return nil, err
		}
		out = append(out, xmlData...)
	}

	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// EntityShapeDeleteCoT generates force-delete events for every shape UID an
// entity's geometry occupies. Callers that stream CoT should send this
// alongside EntityDeleteCoT; it returns nil for entities without a shape.
func EntityShapeDeleteCoT(entity *pb.Entity) ([]byte, error) {
	if entity.Shape == nil || entity.Shape.Geometry == nil {
		return nil, nil
	}

	now := time.Now().UTC().Format(time.RFC3339)

	var out []byte
	for _, item := range flattenPlanar(shapeUIDBase(entity), entity.Shape.Geometry.Planar) {
		xmlData, err := xml.MarshalIndent(deleteEvent(item.uid, now), "", "  ")
		if err != nil {
			return nil, fmt.Errorf("failed to marshal shape delete XML: %w", err)
		}
		out = append(out, xmlData...)
		out = append(out, '\n')
	}

	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// shapeStrokeWeight is the line width for exported shapes. ATAK defaults to 6.0
// when the detail is absent, which is heavy for detection fans.
const shapeStrokeWeight = 1.0

// planarItem is one leaf geometry paired with the CoT UID it is emitted under.
type planarItem struct {
	uid  string
	geom *pb.PlanarGeometry
}

func shapeUIDBase(entity *pb.Entity) string {
	return entity.Id + ".shape"
}

// flattenPlanar walks geometry collections depth-first, naming each leaf by its
// index path so UIDs stay stable across updates.
func flattenPlanar(base string, geom *pb.PlanarGeometry) []planarItem {
	if geom == nil {
		return nil
	}

	if c, ok := geom.Plane.(*pb.PlanarGeometry_Collection); ok {
		var items []planarItem
		for i, child := range c.Collection.GetGeometries() {
			items = append(items, flattenPlanar(fmt.Sprintf("%s.%d", base, i), child)...)
		}
		return items
	}

	return []planarItem{{uid: base, geom: geom}}
}

// shapeDecor is how a shape looks and what it tells, from its entity.
type shapeDecor struct {
	stroke, fill *ColorAttr
	remarks      *Remarks
}

// shapeFillAlpha keeps a filled area translucent over the map.
const shapeFillAlpha = 0x40

func (d shapeDecor) apply(det *Detail, filled bool) {
	det.StrokeColor = d.stroke
	if filled {
		det.FillColor = d.fill
	}
	det.Remarks = d.remarks
}

func marshalPlanarCoT(item planarItem, callsign string, now, stale time.Time, assocLinks []Link, deco shapeDecor) ([]byte, error) {
	style := strokeStyleFor(item.geom)

	switch g := item.geom.Plane.(type) {
	case *pb.PlanarGeometry_Circle:
		return marshalCircleCoT(item.uid, callsign, now, stale, g.Circle, style, assocLinks, deco)

	case *pb.PlanarGeometry_Polygon:
		return marshalPolygonCoT(item.uid, callsign, now, stale, g.Polygon.GetOuter(), true, style, assocLinks, deco)

	case *pb.PlanarGeometry_Line:
		return marshalPolygonCoT(item.uid, callsign, now, stale, g.Line, isRingClosed(g.Line), style, assocLinks, deco)

	case *pb.PlanarGeometry_Point:
		return marshalShapePointCoT(item.uid, callsign, now, stale, g.Point, assocLinks)

	default:
		return nil, nil
	}
}

// strokeStyleFor always returns a style: ATAK only updates the line style of an
// existing shape when the detail is present, so an entity switching back to a
// solid line has to say so explicitly.
func strokeStyleFor(geom *pb.PlanarGeometry) *StrokeStyle {
	switch geom.GetLineStyle() {
	case pb.LineStyle_LineStyleDashed:
		return &StrokeStyle{Value: "dashed"}
	case pb.LineStyle_LineStyleDotted:
		return &StrokeStyle{Value: "dotted"}
	default:
		return &StrokeStyle{Value: "solid"}
	}
}

func marshalShapePointCoT(uid, callsign string, now, stale time.Time, pt *pb.PlanarPoint, assocLinks []Link) ([]byte, error) {
	if pt == nil {
		return nil, nil
	}

	alt := 0.0
	if pt.Altitude != nil {
		alt = *pt.Altitude
	}

	event := Event{
		Version: "2.0",
		Type:    "u-d-p",
		How:     "h-g-i-g-o",
		UID:     uid,
		Time:    now.Format(time.RFC3339),
		Start:   now.Format(time.RFC3339),
		Stale:   stale.Format(time.RFC3339),
		Point: Point{
			Lat: pt.Latitude,
			Lon: pt.Longitude,
			Hae: alt,
			CE:  9999999.0,
			LE:  9999999.0,
		},
		Detail: Detail{
			Contact: Contact{Callsign: callsign},
			Links:   assocLinks,
		},
	}

	xmlData, err := xml.MarshalIndent(event, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to marshal point CoT: %w", err)
	}
	return append(xmlData, '\n'), nil
}

func marshalCircleCoT(uid, callsign string, now, stale time.Time, circle *pb.PlanarCircle, style *StrokeStyle, assocLinks []Link, deco shapeDecor) ([]byte, error) {
	if circle == nil || circle.Center == nil {
		return nil, nil
	}

	alt := 0.0
	if circle.Center.Altitude != nil {
		alt = *circle.Center.Altitude
	}

	event := Event{
		Version: "2.0",
		Type:    "u-d-c-c",
		How:     "h-g-i-g-o",
		UID:     uid,
		Time:    now.Format(time.RFC3339),
		Start:   now.Format(time.RFC3339),
		Stale:   stale.Format(time.RFC3339),
		Point: Point{
			Lat: circle.Center.Latitude,
			Lon: circle.Center.Longitude,
			Hae: alt,
			CE:  9999999.0,
			LE:  9999999.0,
		},
		Detail: Detail{
			Contact:      Contact{Callsign: callsign},
			Links:        assocLinks,
			StrokeStyle:  style,
			StrokeWeight: &WeightAttr{Value: shapeStrokeWeight},
			Shape: &Shape{
				Ellipse: &Ellipse{
					Major: circle.RadiusM,
					Minor: circle.RadiusM,
					Angle: 0,
				},
			},
		},
	}
	deco.apply(&event.Detail, true)

	xmlData, err := xml.MarshalIndent(event, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to marshal circle CoT: %w", err)
	}
	return append(xmlData, '\n'), nil
}

func marshalPolygonCoT(uid, callsign string, now, stale time.Time, ring *pb.PlanarRing, closed bool, style *StrokeStyle, assocLinks []Link, deco shapeDecor) ([]byte, error) {
	if ring == nil || len(ring.Points) < 2 {
		return nil, nil
	}

	// Centroid for the event point
	var latSum, lonSum float64
	for _, pt := range ring.Points {
		latSum += pt.Latitude
		lonSum += pt.Longitude
	}
	n := float64(len(ring.Points))

	links := make([]Link, 0, len(ring.Points))
	for _, pt := range ring.Points {
		alt := 0.0
		if pt.Altitude != nil {
			alt = *pt.Altitude
		}
		links = append(links, Link{
			Point: fmt.Sprintf("%f,%f,%f", pt.Latitude, pt.Longitude, alt),
		})
	}

	// Ensure closed ring for polygon
	if closed && !isPointLinkEqual(links[0], links[len(links)-1]) {
		links = append(links, links[0])
	}

	event := Event{
		Version: "2.0",
		Type:    "u-d-f",
		How:     "h-g-i-g-o",
		UID:     uid,
		Time:    now.Format(time.RFC3339),
		Start:   now.Format(time.RFC3339),
		Stale:   stale.Format(time.RFC3339),
		Point: Point{
			Lat: latSum / n,
			Lon: lonSum / n,
			CE:  9999999.0,
			LE:  9999999.0,
		},
		Detail: Detail{
			Contact:      Contact{Callsign: callsign},
			Links:        append(append([]Link{}, assocLinks...), links...),
			StrokeStyle:  style,
			StrokeWeight: &WeightAttr{Value: shapeStrokeWeight},
		},
	}
	deco.apply(&event.Detail, closed)

	xmlData, err := xml.MarshalIndent(event, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("failed to marshal polygon CoT: %w", err)
	}
	return append(xmlData, '\n'), nil
}

func isRingClosed(ring *pb.PlanarRing) bool {
	if ring == nil || len(ring.Points) < 3 {
		return false
	}
	first := ring.Points[0]
	last := ring.Points[len(ring.Points)-1]
	return first.Latitude == last.Latitude && first.Longitude == last.Longitude
}

func isPointLinkEqual(a, b Link) bool {
	return a.Point == b.Point
}

// SetControllerOrigin sets controller.origin on an entity, used by CoTToEntity.
func SetControllerOrigin(entity *pb.Entity, origin string) {
	if entity.Controller == nil {
		entity.Controller = &pb.Controller{}
	}
	entity.Controller.Origin = proto.String(origin)
}
