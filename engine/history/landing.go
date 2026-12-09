package history

// Where the channels of an MCAP file land when imported. Channels are
// recognized by schema and metadata, never by topic or file name:
//
//	world.EntityChangeBatch, world.EntityChangeEvent, world.Entity
//	                     world changes (an Entity as EntityChangeUpdated)
//	metadata entity and component
//	                     values of that component on that entity, as
//	                     written (a Foxglove type decoded into it)
//	foxglove.CompressedVideo       video_frame samples, and video
//	foxglove.CompressedImage, RawImage  image samples
//	foxglove.RawAudio    audio_frame samples, and audio
//	foxglove.LocationFix geo, reconciled
//	foxglove.ImageAnnotations with metadata annotates  skipped (derived)
//	OTLP logs, traces, metrics     logs, spans and metrics
//	anything else        kept raw: mcap_message samples, mcap_channel first
//
// A channel's entity is the one its metadata names, else the foreign
// channel's <recording>.<escaped topic> (ForeignEntity).

import (
	"errors"
	"fmt"
	"strings"
)

// Landing kinds
const (
	LandWorld   = "world"   // world changes
	LandStream  = "stream"  // samples of Entity's Component, as written
	LandVideo   = "video"   // foxglove.CompressedVideo
	LandImage   = "image"   // foxglove.CompressedImage, RawImage
	LandAudio   = "audio"   // foxglove.RawAudio
	LandGeo     = "geo"     // foxglove.LocationFix
	LandLogs    = "logs"    // OTLP
	LandSpans   = "spans"   // OTLP
	LandMetrics = "metrics" // OTLP
	LandRaw     = "raw"     // kept raw
	LandDerived = "derived" // made anew from the world (annotations): not imported
)

// Schema names recognized on import.
const (
	schemaBatch       = "world.EntityChangeBatch"
	schemaEvent       = "world.EntityChangeEvent"
	schemaEntity      = "world.Entity"
	schemaVideo       = "foxglove.CompressedVideo"
	schemaImage       = "foxglove.CompressedImage"
	schemaRawImage    = "foxglove.RawImage"
	schemaAudio       = "foxglove.RawAudio"
	schemaLocation    = "foxglove.LocationFix"
	schemaAnnotations = "foxglove.ImageAnnotations"
	schemaLogs        = "opentelemetry.proto.logs.v1.LogsData"
	schemaTraces      = "opentelemetry.proto.trace.v1.TracesData"
	schemaMetrics     = "opentelemetry.proto.metrics.v1.MetricsData"
)

// Landing is where a channel of a file lands when imported.
type Landing struct {
	Kind string
	// Entity of a stream: the channel's metadata's, else the foreign
	// channel's id; Component its component's field name, for LandStream
	Entity, Component string
	// Foreign: Entity is made from the topic (no metadata names one)
	Foreign bool
	// Err: the channel cannot be imported (its id too long)
	Err error
}

// LandingOf is where a channel (its topic, schema name, message encoding
// and metadata) of a file of recording lands.
func LandingOf(topic, schema, encoding string, meta map[string]string, recording string) Landing {
	pbuf := encoding == "protobuf" || encoding == ""
	switch {
	case !pbuf:
	case meta["annotates"] != "" && schema == schemaAnnotations:
		return Landing{Kind: LandDerived}
	case schema == schemaLogs:
		return Landing{Kind: LandLogs}
	case schema == schemaTraces:
		return Landing{Kind: LandSpans}
	case schema == schemaMetrics:
		return Landing{Kind: LandMetrics}
	case schema == schemaBatch || schema == schemaEntity:
		return Landing{Kind: LandWorld}
	case schema == schemaEvent && (meta["entity"] == "" || meta["component"] == ""):
		return Landing{Kind: LandWorld}
	}
	l := Landing{Entity: meta["entity"]}
	if l.Entity == "" {
		l.Entity, l.Err = ForeignEntity(recording, topic)
		l.Foreign = true
	}
	switch {
	case !pbuf:
		l.Kind = LandRaw
	case schema == schemaEvent:
		l.Kind, l.Component = LandStream, meta["component"]
		if ComponentNumber(l.Component) == 0 {
			l.Kind, l.Component = LandRaw, ""
		}
	case schema == schemaVideo:
		l.Kind = LandVideo
	case schema == schemaImage || schema == schemaRawImage:
		l.Kind = LandImage
	case schema == schemaAudio:
		l.Kind = LandAudio
	case schema == schemaLocation:
		l.Kind = LandGeo
	default:
		l.Kind = LandRaw
	}
	return l
}

// maxEntityID bounds an entity id made from a topic: a longer one fails
// that channel's import, it is never shortened
const maxEntityID = 250

// ErrIDTooLong: a foreign channel's entity id would be over maxEntityID.
var ErrIDTooLong = errors.New("history: entity id too long")

// EscapeTopic is a topic as part of an entity id: every byte outside
// A-Z a-z 0-9 - _ . as ~XX (hex), ~ included. One to one.
func EscapeTopic(topic string) string {
	var b strings.Builder
	for i := 0; i < len(topic); i++ {
		c := topic[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "~%02X", c)
		}
	}
	return b.String()
}

// ForeignEntity is the entity of a foreign channel (one whose metadata
// names none): <recording>.<escaped topic>, a child of the recording.
func ForeignEntity(recording, topic string) (string, error) {
	id := recording + "." + EscapeTopic(topic)
	if len(id) > maxEntityID {
		return "", fmt.Errorf("%w: channel %q", ErrIDTooLong, topic)
	}
	return id, nil
}

// inRecording fills a reference inside a file to its own channels, which
// may leave the recording out (".~2Fcamera"), with it.
func inRecording(recording, id string) string {
	if strings.HasPrefix(id, ".") && recording != "" {
		return recording + id
	}
	return id
}
