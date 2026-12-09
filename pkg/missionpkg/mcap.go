package missionpkg

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/klauspost/compress/zstd"
)

// MCAP diagnostic pack
//
// A diagnostic pack is a single MCAP file. The node's recorded history is
// merged into it as messages (the same channels as the history segments,
// oldest first), and everything a zip pack holds becomes an attachment under
// the same name: world.yaml, index.json, logs.txt, artifacts/<id>.
// Mission packs stay zip.

// MCAPMagic starts every MCAP file.
var MCAPMagic = []byte{0x89, 'M', 'C', 'A', 'P', '0', '\r', '\n'}

const (
	// MCAPFormat names the pack in its "hydris" metadata record.
	MCAPFormat        = "hydris-diagnostic"
	MCAPFormatVersion = "1"
)

// MCAPPacker writes a pack as MCAP. Like Packer, writes are best effort and
// the first error is returned by Close.
//
// It makes its chunks itself (zstd, of about chunkSize), so that it can say
// which chunk a message went into (Chunk), and where each chunk is in the
// file once written (ChunkOffsets): the mcap writer writes its last chunk
// only on Close, after anything a writer could say of it.
type MCAPPacker struct {
	w       *mcap.Writer
	modTime uint64
	chans   map[string]uint16
	// declared: the channels declared up front, by topic, with their
	// schema's name, for WriteMessageOn to take rather than declare again
	declared map[string]declaredChannel
	lastID   uint16            // the last channel id given
	schemas  map[string]uint16 // by schema name
	seqs     map[uint16]uint32
	names    map[string]bool // attachments written: the first one of a name wins
	err      error

	// the open chunk: its message records, their indexes by channel
	chunk      []byte
	chunkStart uint64
	chunkEnd   uint64
	chunkIdx   map[uint16]*mcap.MessageIndex
	chunkChans []uint16 // in the order of their first message in it
	compressed []byte
}

// chunkSize: a chunk is written once its records reach about this
const chunkSize = 1 << 20

// chunkEncoder compresses every pack's chunks (EncodeAll is safe for
// concurrent use).
var chunkEncoder = sync.OnceValues(func() (*zstd.Encoder, error) {
	return zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedDefault))
})

type declaredChannel struct {
	id     uint16
	schema string
}

// Channel is a topic a pack carries messages on, with the schema of its
// messages. Channels sharing a schema (by name) share it in the file.
type Channel struct {
	Topic  string
	Schema mcap.Schema
}

// NewMCAPPacker starts an MCAP pack with a channel per entry of channels
// (none: attachments only). meta is stored in the "hydris" metadata record
// next to the format name.
func NewMCAPPacker(w io.Writer, modTime time.Time, channels []Channel, meta map[string]string) *MCAPPacker {
	p := &MCAPPacker{modTime: uint64(modTime.UnixNano()), chans: map[string]uint16{}, schemas: map[string]uint16{}, seqs: map[uint16]uint32{}, names: map[string]bool{}, //nolint:gosec // after 1970
		chunkIdx: map[uint16]*mcap.MessageIndex{}}
	mw, err := mcap.NewWriter(w, &mcap.WriterOptions{IncludeCRC: true})
	if err != nil {
		p.err = err
		return p
	}
	p.w = mw
	md := map[string]string{"format": MCAPFormat, "version": MCAPFormatVersion}
	for k, v := range meta {
		md[k] = v
	}
	errs := []error{
		mw.WriteHeader(&mcap.Header{Profile: "", Library: "hydris"}),
		mw.WriteMetadata(&mcap.Metadata{Name: "hydris", Metadata: md}),
	}
	p.err = errors.Join(errs...)
	p.declared = map[string]declaredChannel{}
	for _, c := range channels {
		p.declared[c.Topic] = declaredChannel{p.addChannel(c.Topic, c.Schema, "", nil), c.Schema.Name}
	}
	return p
}

// addChannel writes a channel for topic, of messages encoded as encoding
// ("protobuf" when empty), and its schema unless written.
func (p *MCAPPacker) addChannel(topic string, schema mcap.Schema, encoding string, meta map[string]string) uint16 {
	if encoding == "" {
		encoding = "protobuf"
	}
	if p.err != nil {
		return 0
	}
	// a channel without a schema has schema id 0
	key := schema.Name + "\x00" + schema.Encoding
	sid, ok := p.schemas[key]
	if !ok && (schema.Name != "" || schema.Encoding != "" || len(schema.Data) > 0) {
		sid = uint16(len(p.schemas) + 1) //nolint:gosec // few schemas
		schema.ID = sid
		p.schemas[key] = sid
		if err := p.w.WriteSchema(&schema); err != nil {
			p.err = err
			return 0
		}
	}
	// a counter, not the size of chans: WriteMessageOn re-keys entries
	p.lastID++
	id := p.lastID
	p.chans[topic] = id
	if err := p.w.WriteChannel(&mcap.Channel{ID: id, SchemaID: sid, Topic: topic, MessageEncoding: encoding, Metadata: meta}); err != nil {
		p.err = err
	}
	return id
}

// WriteMessageOn appends one message on topic, on a channel of schema,
// message encoding ("protobuf" when empty) and meta, written before its
// first message: one topic can have a channel per schema.
func (p *MCAPPacker) WriteMessageOn(topic string, schema mcap.Schema, encoding string, meta map[string]string, logT, pubT uint64, data []byte) error {
	key := topic + "\x00" + schema.Name
	if _, ok := p.chans[key]; !ok {
		// the channel declared up front, when it is of this schema and
		// carries no metadata of its own; else one of its own
		if d, ok := p.declared[topic]; ok && d.schema == schema.Name && len(meta) == 0 && (encoding == "" || encoding == "protobuf") {
			p.chans[key] = d.id
		} else {
			id := p.addChannel(topic, schema, encoding, meta)
			delete(p.chans, topic)
			p.chans[key] = id
		}
	}
	return p.WriteMessage(key, logT, pubT, data)
}

// ChannelID is the id of the channel of topic and schema (by name) that
// WriteMessageOn wrote on, 0 when none.
func (p *MCAPPacker) ChannelID(topic, schema string) uint16 {
	return p.chans[topic+"\x00"+schema]
}

// WriteMessage appends one message on topic.
func (p *MCAPPacker) WriteMessage(topic string, logT, pubT uint64, data []byte) error {
	if p.err != nil {
		return p.err
	}
	id, ok := p.chans[topic]
	if !ok {
		return fmt.Errorf("missionpkg: unknown topic %q", topic)
	}
	p.seqs[id]++
	rec := 2 + 4 + 8 + 8 + len(data)
	if len(p.chunk) > 0 && len(p.chunk)+9+rec > chunkSize {
		if err := p.Flush(); err != nil {
			return err
		}
	}
	off := uint64(len(p.chunk))
	p.chunk = append(p.chunk, byte(mcap.OpMessage))
	p.chunk = binary.LittleEndian.AppendUint64(p.chunk, uint64(rec)) //nolint:gosec // a length
	p.chunk = binary.LittleEndian.AppendUint16(p.chunk, id)
	p.chunk = binary.LittleEndian.AppendUint32(p.chunk, p.seqs[id])
	p.chunk = binary.LittleEndian.AppendUint64(p.chunk, logT)
	p.chunk = binary.LittleEndian.AppendUint64(p.chunk, pubT)
	p.chunk = append(p.chunk, data...)
	if off == 0 || logT < p.chunkStart {
		p.chunkStart = logT
	}
	p.chunkEnd = max(p.chunkEnd, logT)
	idx := p.chunkIdx[id]
	if idx == nil {
		idx = &mcap.MessageIndex{ChannelID: id}
		p.chunkIdx[id] = idx
	}
	if idx.IsEmpty() {
		p.chunkChans = append(p.chunkChans, id)
	}
	idx.Add(logT, off)
	st := p.w.Statistics
	st.MessageCount++
	st.ChannelMessageCounts[id]++
	return nil
}

// Chunk is the number of the chunk the next message goes into, as long as
// Flush is not called: the chunks are numbered from 0 in the order written.
func (p *MCAPPacker) Chunk() int { return len(p.w.ChunkIndexes) }

// Flush writes the open chunk, if any: the next message starts a chunk.
func (p *MCAPPacker) Flush() error {
	if p.err != nil || len(p.chunk) == 0 {
		return p.err
	}
	enc, err := chunkEncoder()
	if err != nil {
		p.err = fmt.Errorf("mcap chunk: %w", err)
		return p.err
	}
	p.compressed = enc.EncodeAll(p.chunk, p.compressed[:0])
	idxs := make([]*mcap.MessageIndex, 0, len(p.chunkChans))
	for _, id := range p.chunkChans {
		idxs = append(idxs, p.chunkIdx[id])
	}
	err = p.w.WriteChunkWithIndexes(&mcap.Chunk{
		MessageStartTime: p.chunkStart, MessageEndTime: p.chunkEnd,
		UncompressedSize: uint64(len(p.chunk)), UncompressedCRC: crc32.ChecksumIEEE(p.chunk),
		Compression: string(mcap.CompressionZSTD), Records: p.compressed,
	}, idxs)
	if err != nil {
		p.err = fmt.Errorf("mcap chunk: %w", err)
		return p.err
	}
	for _, id := range p.chunkChans {
		p.chunkIdx[id].Reset()
	}
	p.chunk, p.chunkChans, p.chunkStart, p.chunkEnd = p.chunk[:0], p.chunkChans[:0], 0, 0
	return nil
}

// ChunkOffsets are the offsets in the file of the chunks written, by their
// number.
func (p *MCAPPacker) ChunkOffsets() []uint64 {
	out := make([]uint64, len(p.w.ChunkIndexes))
	for i, ci := range p.w.ChunkIndexes {
		out[i] = ci.ChunkStartOffset
	}
	return out
}

func (p *MCAPPacker) WriteWorld(yaml []byte) {
	p.WriteAttachment("world.yaml", "application/yaml", int64(len(yaml)), bytes.NewReader(yaml))
}

func (p *MCAPPacker) WriteIndex(idx Index) {
	if p.err != nil {
		return
	}
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		p.err = fmt.Errorf("marshal index: %w", err)
		return
	}
	p.WriteAttachment("index.json", "application/json", int64(len(data)), bytes.NewReader(data))
}

func (p *MCAPPacker) WriteLogs(src io.WriterTo) {
	var buf bytes.Buffer
	if _, err := src.WriteTo(&buf); err != nil {
		p.err = fmt.Errorf("logs: %w", err)
		return
	}
	p.WriteAttachment("logs.txt", "text/plain", int64(buf.Len()), &buf)
}

// WriteArtifact attaches an artifact blob of mediaType (octet-stream if
// unset). An attachment states its size up front: a file is streamed,
// anything else is buffered first.
func (p *MCAPPacker) WriteArtifact(id, mediaType string, body io.Reader) {
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	if f, ok := body.(interface{ Stat() (os.FileInfo, error) }); ok {
		if st, err := f.Stat(); err == nil {
			p.WriteAttachment("artifacts/"+id, mediaType, st.Size(), body)
			return
		}
	}
	data, err := io.ReadAll(body)
	if err != nil {
		p.err = fmt.Errorf("artifact %s: %w", id, err)
		return
	}
	p.WriteAttachment("artifacts/"+id, mediaType, int64(len(data)), bytes.NewReader(data))
}

// WriteAttachment adds a file under name, unless one of that name was
// written already.
func (p *MCAPPacker) WriteAttachment(name, mediaType string, size int64, r io.Reader) {
	if p.err != nil || p.names[name] {
		return
	}
	p.names[name] = true
	// the messages before it go before it
	if p.Flush() != nil {
		return
	}
	err := p.w.WriteAttachment(&mcap.Attachment{
		LogTime: p.modTime, CreateTime: p.modTime, Name: name, MediaType: mediaType,
		DataSize: uint64(size), Data: io.LimitReader(r, size), //nolint:gosec // a size
	})
	if err != nil {
		p.err = fmt.Errorf("mcap attachment %s: %w", name, err)
	}
}

func (p *MCAPPacker) Close() error {
	if p.w != nil {
		_ = p.Flush()
		if err := p.w.Close(); err != nil && p.err == nil {
			p.err = err
		}
	}
	return p.err
}

// ErrNoHydris is returned for an MCAP file that holds nothing of hydris: no
// "hydris" metadata, no pack attachments and no world.EntityChangeBatch
// channel.
var ErrNoHydris = errors.New("missionpkg: the mcap file contains no hydris data")

// History describes the recorded history merged into an MCAP pack.
type History struct {
	// Messages counts every message, the telemetry below included.
	Messages uint64
	Start    time.Time
	End      time.Time
	// Logs and Spans count the messages on the node's telemetry channels
	// (otel/logs: one log record each; otel/traces: a batch of spans each).
	Logs  uint64
	Spans uint64
}

// IsMCAP reports whether r starts with the MCAP magic.
func IsMCAP(r io.ReaderAt) bool {
	b := make([]byte, len(MCAPMagic))
	n, _ := r.ReadAt(b, 0)
	return n == len(b) && bytes.Equal(b, MCAPMagic)
}

// unpackMCAP reads an MCAP pack. Attachments are found by the lexer, which
// skips the history chunks without decompressing them, so a pack whose
// download was cut short still yields what it holds. The history is
// summarized from the summary section when there is one.
func unpackMCAP(ctx context.Context, r io.ReaderAt, size int64) (Unpacked, error) {
	var out Unpacked
	var inflated int64
	// a refused attachment fails the unpack; only a file cut short does not
	var refused error
	onAttachment := func(ar *mcap.AttachmentReader) error {
		if refused = ctx.Err(); refused != nil {
			return refused
		}
		name := path.Clean(ar.Name)
		if strings.Contains(name, "..") || path.IsAbs(name) {
			refused = fmt.Errorf("missionpkg: unsafe attachment %q", ar.Name)
			return refused
		}
		remaining := maxDecompressedBytes - inflated
		data, err := io.ReadAll(io.LimitReader(ar.Data(), remaining+1))
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err) // cut short
		}
		if int64(len(data)) > remaining {
			refused = fmt.Errorf("missionpkg: attachments exceed %d byte limit", maxDecompressedBytes)
			return refused
		}
		inflated += int64(len(data))
		refused = out.add(name, data)
		return refused
	}
	// chunks are skipped undecompressed; records (attachments) are capped like
	// a zip pack's contents, as a crafted file can claim any length
	lex, err := mcap.NewLexer(io.NewSectionReader(r, 0, size), &mcap.LexerOptions{
		EmitChunks: true, AttachmentCallback: onAttachment, MaxRecordSize: int(maxDecompressedBytes),
	})
	if err != nil {
		return out, fmt.Errorf("missionpkg: not an mcap pack: %w", err)
	}
	defer lex.Close()
	hydris := false
	for {
		tok, rec, err := lex.Next(nil)
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			break
		}
		switch tok {
		case mcap.TokenMetadata:
			if md, perr := mcap.ParseMetadata(rec); perr == nil && md.Name == "hydris" {
				hydris = true
			}
		case mcap.TokenSchema:
			if sc, perr := mcap.ParseSchema(rec); perr == nil && sc.Name == "world.EntityChangeBatch" {
				hydris = true
			}
		}
		if err != nil {
			if refused == nil && out.World != nil {
				break // cut short after the world: keep what was read
			}
			return out, err
		}
	}

	if !hydris && out.World == nil && len(out.Artifacts) == 0 {
		return out, ErrNoHydris
	}

	if rd, err := mcap.NewReader(io.NewSectionReader(r, 0, size)); err == nil {
		if info, err := rd.Info(); err == nil && info.Statistics != nil && info.Statistics.MessageCount > 0 {
			st := info.Statistics
			out.History = &History{
				Messages: st.MessageCount,
				Start:    time.Unix(0, int64(st.MessageStartTime)), //nolint:gosec // fits until 2262
				End:      time.Unix(0, int64(st.MessageEndTime)),   //nolint:gosec // fits until 2262
			}
			for id, n := range st.ChannelMessageCounts {
				if c := info.Channels[id]; c != nil {
					switch c.Topic {
					case "otel/logs":
						out.History.Logs += n
					case "otel/traces":
						out.History.Spans += n
					}
				}
			}
		}
	}
	return out, nil
}

// add files an entry by its pack name, the same for zip and MCAP packs.
func (out *Unpacked) add(name string, data []byte) error {
	switch {
	case name == "world.yaml":
		out.World = data
	case name == "index.json":
		data = bytes.TrimSpace(data)
		if len(data) == 0 {
			return nil
		}
		if err := json.Unmarshal(data, &out.Index); err != nil {
			return fmt.Errorf("parse index.json: %w", err)
		}
	case name == "logs.txt":
		out.Logs = data
	case strings.HasPrefix(name, "artifacts/"):
		if id := strings.TrimPrefix(name, "artifacts/"); id != "" {
			out.Artifacts = append(out.Artifacts, Artifact{ID: id, Data: data})
		}
	}
	return nil
}
