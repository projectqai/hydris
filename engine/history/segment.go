package history

// A segment is one file of a recording: a standard MCAP file, written as
// its messages come and sealed with the standard summary when the next one
// starts.
//
// Messages go into uncompressed chunks of about a second, each written to
// the file as it is recorded: a chunk's header is written first with
// placeholders (its end, its sizes; see mcaprec.go) and completed in place
// when the chunk is, followed by its message index. A reader of a file cut
// short (a crash) takes the end of the file as the end of its last chunk:
// nothing written is lost but a torn last record. On the next start the
// recorder completes such a file and seals it (recoverSegment).
//
// The writes are buffered in memory (writeBuf) and go to the file when the
// buffer fills, when a chunk is completed, before every sync and when a
// reader takes a snapshot of the open file's index: what a reader is
// told of is on disk, what is synced is synced at the same points as
// unbuffered. A crash of the process may lose what was buffered (at most
// the open chunk's last writeBuf bytes); the file is recovered as one cut
// short there.
//
// With compression (segmentMeta.Compression "zstd"), the payloads of the
// channels that are not media (the world, logs, spans, detections, frames
// that are neither video nor images) are compressed, media as they are:
// the compressed messages of a chunk are one zstd stream, flushed after
// each, so that each is whole on disk when written and the stream's context
// carries from one to the next. Each payload is preceded in the stream by
// its length (a uvarint). A file that starts with a keyframe of the world
// (segmentMeta.Dict) compresses every chunk after the first with that
// keyframe as a raw dictionary: the changes after it are mostly of the
// entities in it. The first chunk holds the keyframe alone, compressed
// without. Such channels say so in their message encoding (zstdEncoding):
// other tools see their payloads as opaque; an export decompresses them.

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"sync"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/klauspost/compress/zstd"
	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/proto"
)

const (
	// mcapProfile is what the recorder's files say they are
	mcapProfile = "hydris"
	// zstdPrefix starts the message encoding of a compressed channel: the
	// encoding of its payloads follows
	zstdPrefix = "hydris-zstd-stream+"
	// dictID names the raw dictionary of a file's compressed chunks
	dictID = 1
	// maxDict bounds the dictionary taken from a keyframe
	maxDict = 4 << 20
	// metaFile names the recorder's metadata record saying what a file is,
	// written first
	metaFile = "hydris"
	// IndexAttachment names the attachment holding a sealed file's index
	// (world.HistoryIndex, see index.go), and IndexMediaType its type
	IndexAttachment = "hydris/index"
	IndexMediaType  = "application/x-protobuf; proto=world.HistoryIndex"
	// wholeChunk: a chunk this small is read whole, a larger one message
	// by message
	wholeChunk = 1 << 20
)

// segmentMeta is what a file says about itself, first thing.
type segmentMeta struct {
	Recording   string
	Node        string
	Compression string // "zstd" or ""
	// Dict: the first message is a keyframe, the dictionary of the
	// compressed chunks after the first
	Dict bool
}

func (m segmentMeta) fields() map[string]string {
	f := map[string]string{"recording": m.Recording, "node": m.Node, "compression": m.Compression}
	if m.Dict {
		f["dict"] = "keyframe"
	}
	return f
}

func segmentMetaFrom(f map[string]string) segmentMeta {
	return segmentMeta{Recording: f["recording"], Node: f["node"], Compression: f["compression"], Dict: f["dict"] == "keyframe"}
}

type chanInfo struct {
	id         uint16
	schema     *mcap.Schema
	topic      string
	encoding   string // of the payloads, compressed or not
	meta       map[string]string
	compressed bool
}

type chunkInfo struct {
	off        int64 // the chunk record's offset in the file
	recordsLen int64
	start, end uint64
	// pub0 is the publish (accepted) time of the chunk's first message,
	// once known (pubKnown); chunks are in accepted order
	pub0     uint64
	pubKnown bool
	// late: the writer's chunk of rows older than the file's keyframe
	late bool
	// index: per channel, its messages' times and offsets from the first
	// record of the chunk, in the order written
	index map[uint16][]indexEntry
	// where the message index records after the chunk are, once written
	indexOffsets map[uint16]uint64
	indexLen     uint64
}

func (c *chunkInfo) recordsOff() int64   { return c.off + chunkHeaderLen }
func (c *chunkInfo) recordLength() int64 { return chunkHeaderLen + c.recordsLen }

// fileIndex is what is known of a file without reading its messages: its
// channels, its chunks and their message index. The
// writer of an open file adds to it as it writes, under mu.
type fileIndex struct {
	mu   sync.RWMutex
	path string
	meta segmentMeta
	// hindex is a sealed file's own index (nil until read or rebuilt)
	hindex      *pb.HistoryIndex
	first, last uint64
	// lastPub is the publish (accepted) time of the last message written
	lastPub  uint64
	pubOnce  sync.Once
	size     int64
	sealed   bool
	schemas  map[uint16]*mcap.Schema
	channels map[uint16]*chanInfo
	byTopic  map[string]*chanInfo
	chunks   []*chunkInfo
	// where the metadata record saying what the file is is, for the
	// summary's metadata index
	metaOff, metaLen int64

	// flush writes what the writer of an open file buffered
	flush func() error

	dictOnce sync.Once
	dict     []byte
	dictErr  error
	// decoders of the compressed chunks with the dictionary, shared with
	// the snapshots of an open file
	decoders *decoderPool

	// stored: a view of a stored import, its chunks read as ours (stored.go)
	stored *storedView
}

func newFileIndex(path string) *fileIndex {
	return &fileIndex{path: path, decoders: &decoderPool{}, schemas: map[uint16]*mcap.Schema{}, channels: map[uint16]*chanInfo{}, byTopic: map[string]*chanInfo{}}
}

// liveIndex is the index of the file being written, as far as it is.
func (w *segmentWriter) liveIndex() *pb.HistoryIndex {
	w.ix.mu.RLock()
	defer w.ix.mu.RUnlock()
	return w.x.index()
}

// snapshot is a copy a reader can use while the writer goes on: the
// chunks and their index as they are now.
func (ix *fileIndex) snapshot() *fileIndex {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	if ix.sealed {
		return ix
	}
	if ix.flush != nil {
		// what it is told of is in the file
		_ = ix.flush()
	}
	s := &fileIndex{path: ix.path, meta: ix.meta, first: ix.first, last: ix.last, size: ix.size, lastPub: ix.lastPub,
		schemas: ix.schemas, decoders: ix.decoders, channels: map[uint16]*chanInfo{}, byTopic: map[string]*chanInfo{}}
	for id, c := range ix.channels {
		s.channels[id], s.byTopic[c.topic] = c, c
	}
	for _, c := range ix.chunks {
		cc := *c
		cc.index = make(map[uint16][]indexEntry, len(c.index))
		for id, es := range c.index {
			cc.index[id] = slices.Clone(es)
		}
		s.chunks = append(s.chunks, &cc)
	}
	// the dictionary is the same file's: share what was decoded of it
	s.dict, s.dictErr = ix.dictionary()
	return s
}

// ---------------------------------------------------------------------------
// writing

// segmentWriter writes one file. Not safe for concurrent use; readers use
// its index's snapshot.
type segmentWriter struct {
	f *os.File
	// fmu guards buf and flushed: the snapshot of a reader flushes too
	fmu     sync.Mutex
	buf     []byte // written, not yet in the file: from flushed on
	flushed int64  // the file's size as written to it
	ix      *fileIndex
	off     int64
	open    *chunkInfo
	seq     uint32

	compress bool
	enc      *zstd.Encoder // for the open chunk
	plain    *zstd.Encoder // without a dictionary
	dictEnc  *zstd.Encoder // with the keyframe's
	zbuf     bytes.Buffer
	zopen    bool // the open chunk's stream has begun

	nextSchema, nextChan uint16
	schemaIDs            map[string]uint16

	// kfT is the time of the file's keyframe, its start: rows of an older
	// fresh are late and go into chunks of their own
	kfT uint64
	// x derives the file's index from what is written
	x *indexer
}

// writeBuf is how much is buffered before it is written to the file
const writeBuf = 1 << 20

func newEncoder(dict []byte) (*zstd.Encoder, error) {
	opts := []zstd.EOption{
		zstd.WithEncoderConcurrency(1), zstd.WithEncoderCRC(false), zstd.WithEncoderLevel(zstd.SpeedFastest),
		zstd.WithLowerEncoderMem(true), zstd.WithWindowSize(1 << 22),
	}
	if len(dict) > 0 {
		opts = append(opts, zstd.WithEncoderDictRaw(dictID, dict))
	}
	return zstd.NewWriter(nil, opts...)
}

// createSegment starts a file. With a keyframe, the file starts with it,
// in a chunk of its own; with compression, it is the dictionary of the
// chunks after.
func createSegment(path string, meta segmentMeta, keyframe *pendingMessage) (*segmentWriter, error) {
	meta.Dict = meta.Compression == "zstd" && keyframe != nil && len(keyframe.data) > 0
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	w := &segmentWriter{f: f, ix: newFileIndex(path), compress: meta.Compression == "zstd", schemaIDs: map[string]uint16{}, nextSchema: 1, nextChan: 1, x: newIndexer()}
	w.ix.flush = w.flush
	if keyframe != nil {
		w.kfT = keyframe.logT
	}
	w.ix.meta = meta
	if w.compress {
		if w.plain, err = newEncoder(nil); err != nil {
			_ = f.Close()
			return nil, err
		}
		w.enc = w.plain
	}
	head := append(slices.Clone(mcapMagic), recHeader(mcapProfile, "hydris")...)
	md := recMetadata(metaFile, meta.fields())
	w.ix.metaOff, w.ix.metaLen = int64(len(head)), int64(len(md))
	head = append(head, md...)
	if err := w.write(head); err != nil {
		_ = f.Close()
		return nil, err
	}
	if keyframe != nil {
		if err := w.add(keyframe); err != nil {
			_ = f.Close()
			return nil, err
		}
		if meta.Dict {
			if err := w.closeChunk(); err != nil {
				_ = f.Close()
				return nil, err
			}
			if w.dictEnc, err = newEncoder(dictFrom(keyframe.data)); err != nil {
				_ = f.Close()
				return nil, err
			}
			w.enc = w.dictEnc
			w.ix.mu.Lock()
			w.ix.dictOnce.Do(func() { w.ix.dict = dictFrom(keyframe.data) })
			w.ix.mu.Unlock()
		}
	}
	return w, nil
}

// dictFrom is the dictionary a keyframe makes: its end when it is large,
// zstd looking back from the dictionary's end first.
func dictFrom(keyframe []byte) []byte {
	if len(keyframe) > maxDict {
		keyframe = keyframe[len(keyframe)-maxDict:]
	}
	return keyframe
}

// write appends b to the file, buffered.
func (w *segmentWriter) write(b []byte) error {
	w.fmu.Lock()
	var err error
	if len(w.buf)+len(b) > writeBuf {
		err = w.flushLocked()
	}
	if err == nil {
		if len(w.buf) == 0 && len(b) >= writeBuf {
			var n int
			n, err = w.f.Write(b)
			w.flushed += int64(n)
			if n < len(b) {
				w.buf = append(w.buf, b[n:]...)
			}
		} else {
			if w.buf == nil {
				w.buf = make([]byte, 0, writeBuf)
			}
			w.buf = append(w.buf, b...)
		}
	}
	w.fmu.Unlock()
	w.off += int64(len(b))
	w.ix.mu.Lock()
	w.ix.size = w.off
	w.ix.mu.Unlock()
	return err
}

// flush writes what is buffered to the file.
func (w *segmentWriter) flush() error {
	w.fmu.Lock()
	defer w.fmu.Unlock()
	return w.flushLocked()
}

func (w *segmentWriter) flushLocked() error {
	if len(w.buf) == 0 {
		return nil
	}
	n, err := w.f.Write(w.buf)
	w.flushed += int64(n)
	w.buf = w.buf[:copy(w.buf, w.buf[n:])]
	return err
}

// writeAt overwrites what was written at off: in the buffer while it is
// there, else in the file (what is buffered written first).
func (w *segmentWriter) writeAt(at []int64, vals [][]byte) error {
	w.fmu.Lock()
	defer w.fmu.Unlock()
	inBuf := true
	for _, a := range at {
		inBuf = inBuf && a >= w.flushed
	}
	if inBuf {
		for i, a := range at {
			copy(w.buf[a-w.flushed:], vals[i])
		}
		return nil
	}
	if err := w.flushLocked(); err != nil {
		return err
	}
	// end first: a header with the length but not the end would be
	// believed
	for i := len(at) - 1; i >= 0; i-- {
		if _, err := w.f.WriteAt(vals[i], at[i]); err != nil {
			return err
		}
	}
	return nil
}

// pendingMessage is a message to write.
type pendingMessage struct {
	topic      string
	schema     *mcap.Schema
	encoding   string
	meta       map[string]string
	compressed bool // to be compressed, with compression on
	logT, pubT uint64
	data       []byte
}

// channel is the channel of a message, declared in the open chunk the
// first time.
func (w *segmentWriter) channel(m *pendingMessage) (*chanInfo, []byte) {
	w.ix.mu.RLock()
	c := w.ix.byTopic[m.topic]
	w.ix.mu.RUnlock()
	if c != nil {
		return c, nil
	}
	var out []byte
	sid, ok := w.schemaIDs[m.schema.Name]
	if !ok {
		sid = w.nextSchema
		w.nextSchema++
		w.schemaIDs[m.schema.Name] = sid
		out = append(out, recSchema(sid, m.schema.Name, m.schema.Encoding, m.schema.Data)...)
		w.ix.mu.Lock()
		w.ix.schemas[sid] = &mcap.Schema{ID: sid, Name: m.schema.Name, Encoding: m.schema.Encoding, Data: m.schema.Data}
		w.ix.mu.Unlock()
	}
	c = &chanInfo{id: w.nextChan, schema: w.ix.schemaByID(sid), topic: m.topic, encoding: m.encoding, meta: m.meta, compressed: m.compressed && w.compress}
	w.nextChan++
	enc := c.encoding
	if c.compressed {
		enc = zstdPrefix + enc
	}
	out = append(out, recChannel(c.id, sid, c.topic, enc, c.meta)...)
	w.ix.mu.Lock()
	w.ix.channels[c.id], w.ix.byTopic[c.topic] = c, c
	w.ix.mu.Unlock()
	return c, out
}

func (ix *fileIndex) schemaByID(id uint16) *mcap.Schema {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.schemas[id]
}

// add writes one message to the open chunk, opening one when none is. A
// late row (fresh before the file's keyframe) goes into a chunk of late
// rows, the others into chunks of their own.
func (w *segmentWriter) add(m *pendingMessage) error {
	var out []byte
	late := m.logT < w.kfT
	if w.open != nil && w.open.late != late {
		if err := w.closeChunk(); err != nil {
			return err
		}
	}
	if w.open == nil {
		w.open = &chunkInfo{off: w.off, start: m.logT, end: m.logT, index: map[uint16][]indexEntry{}, pub0: m.pubT, pubKnown: true, late: late}
		out = chunkHeader(m.logT)
		w.zopen = false
	}
	c, decl := w.channel(m)
	out = append(out, decl...)
	data := m.data
	if c.compressed {
		var err error
		if data, err = w.compressed(m.data); err != nil {
			return err
		}
	}
	at := w.off + int64(len(out)) - w.open.recordsOff()
	w.seq++
	out = appendMessage(out, c.id, w.seq, m.logT, m.pubT, data)
	if err := w.write(out); err != nil {
		return err
	}
	w.ix.mu.Lock()
	w.open.index[c.id] = append(w.open.index[c.id], indexEntry{m.logT, uint64(at)}) //nolint:gosec // an offset
	w.open.start, w.open.end = min(w.open.start, m.logT), max(w.open.end, m.logT)
	w.open.recordsLen = w.off - w.open.recordsOff()
	if len(w.ix.chunks) == 0 || w.ix.chunks[len(w.ix.chunks)-1] != w.open {
		w.ix.chunks = append(w.ix.chunks, w.open)
	}
	if w.ix.first == 0 || m.logT < w.ix.first {
		w.ix.first = m.logT
	}
	w.ix.last = max(w.ix.last, m.logT)
	w.ix.lastPub = m.pubT
	if w.x != nil {
		w.x.add(c, message{channel: c.id, logT: m.logT, pubT: m.pubT, data: m.data, chunk: uint64(w.open.off)}) //nolint:gosec // an offset
	}
	w.ix.mu.Unlock()
	return nil
}

// compressed is a payload as the open chunk's stream has it, flushed: all
// that is needed to decode it is on disk with it.
func (w *segmentWriter) compressed(payload []byte) ([]byte, error) {
	w.zbuf.Reset()
	if !w.zopen {
		w.enc.Reset(&w.zbuf)
		w.zopen = true
	}
	var n [binary.MaxVarintLen64]byte
	if _, err := w.enc.Write(n[:binary.PutUvarint(n[:], uint64(len(payload)))]); err != nil {
		return nil, err
	}
	if _, err := w.enc.Write(payload); err != nil {
		return nil, err
	}
	if err := w.enc.Flush(); err != nil {
		return nil, err
	}
	return slices.Clone(w.zbuf.Bytes()), nil
}

// chunkOpenFor is how long the open chunk spans, and its size.
func (w *segmentWriter) chunkOpenFor() (span uint64, size int64, open bool) {
	if w.open == nil {
		return 0, 0, false
	}
	return w.open.end - w.open.start, w.open.recordsLen, true
}

// closeChunk completes the open chunk's header and writes its message
// index.
func (w *segmentWriter) closeChunk() error {
	c := w.open
	if c == nil {
		return nil
	}
	w.open = nil
	at, vals := chunkPatch(c.end, uint64(c.recordsLen)) //nolint:gosec // a size
	for i := range at {
		at[i] += c.off
	}
	if err := w.writeAt(at, vals); err != nil {
		return err
	}
	offsets := map[uint16]uint64{}
	var out []byte
	start := w.off
	for _, id := range sortedChannels(c.index) {
		offsets[id] = uint64(start) + uint64(len(out)) //nolint:gosec // an offset
		out = append(out, recMessageIndex(id, c.index[id])...)
	}
	if err := w.write(out); err != nil {
		return err
	}
	w.ix.mu.Lock()
	c.indexOffsets, c.indexLen = offsets, uint64(len(out))
	w.ix.mu.Unlock()
	return w.flush()
}

func (w *segmentWriter) sync() error {
	if err := w.flush(); err != nil {
		return err
	}
	return w.f.Sync()
}

// seal completes the file: the last chunk, its index (the writer's own
// when idx is nil), the summary and the footer. The file is closed after.
func (w *segmentWriter) seal(idx *pb.HistoryIndex) error {
	defer func() { _ = w.f.Close() }()
	if err := w.closeChunk(); err != nil {
		return err
	}
	if idx == nil {
		w.ix.mu.Lock()
		idx = w.x.take()
		w.ix.mu.Unlock()
	}
	data, err := proto.Marshal(idx)
	if err != nil {
		return err
	}
	w.ix.mu.Lock()
	w.ix.hindex = idx
	w.ix.mu.Unlock()
	attOff := w.off
	att := recAttachment(w.ix.last, IndexAttachment, IndexMediaType, data)
	out := append(att, recDataEnd()...)
	if err := w.write(out); err != nil {
		return err
	}
	if err := w.sync(); err != nil {
		return err
	}
	ix := w.ix
	ix.mu.RLock()
	summaryStart := w.off
	var summary []byte
	type group struct {
		op         byte
		start, len int64
	}
	var groups []group
	addGroup := func(op byte, recs []byte) {
		if len(recs) == 0 {
			return
		}
		groups = append(groups, group{op, summaryStart + int64(len(summary)), int64(len(recs))})
		summary = append(summary, recs...)
	}
	var recs []byte
	for _, id := range sortedChannels(ix.schemas) {
		s := ix.schemas[id]
		recs = append(recs, recSchema(id, s.Name, s.Encoding, s.Data)...)
	}
	addGroup(opSchema, recs)
	recs = nil
	for _, id := range sortedChannels(ix.channels) {
		c := ix.channels[id]
		enc := c.encoding
		if c.compressed {
			enc = zstdPrefix + enc
		}
		recs = append(recs, recChannel(id, c.schema.ID, c.topic, enc, c.meta)...)
	}
	addGroup(opChannel, recs)
	addGroup(opStatistics, recStatistics(ix))
	recs = nil
	for _, c := range ix.chunks {
		recs = append(recs, recChunkIndex(c, c.indexOffsets, c.indexLen)...)
	}
	addGroup(opChunkIndex, recs)
	addGroup(opAttachmentIndex, recAttachmentIndex(attOff, int64(len(att)), ix.last, IndexAttachment, IndexMediaType, int64(len(data))))
	if ix.metaLen > 0 {
		addGroup(opMetadataIndex, recMetadataIndex(ix.metaOff, ix.metaLen, metaFile))
	}
	ix.mu.RUnlock()
	offsetStart := summaryStart + int64(len(summary))
	for _, g := range groups {
		summary = append(summary, recSummaryOffset(g.op, g.start, g.len)...)
	}
	summary = append(summary, recFooter(summaryStart, offsetStart)...)
	summary = append(summary, mcapMagic...)
	if err := w.write(summary); err != nil {
		return err
	}
	if err := w.sync(); err != nil {
		return err
	}
	ix.mu.Lock()
	ix.sealed = true
	ix.mu.Unlock()
	return nil
}

// ---------------------------------------------------------------------------
// opening

var errNotSealed = errors.New("history: file not sealed")

// openSegment reads a sealed file's index: its footer, summary and message
// indexes. errNotSealed: it has no footer (recoverSegment).
func openSegment(path string) (*fileIndex, error) { return readSegment(path, true) }

// readSegment reads a sealed file's summary and what the recorder says it
// holds; with messages its chunks' message indexes too, a read per chunk:
// what reading its messages needs, not what the timeline needs.
func readSegment(path string, messages bool) (*fileIndex, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	if size < int64(len(mcapMagic))*2+footerLen {
		return nil, errNotSealed
	}
	tail := make([]byte, footerLen)
	if _, err := f.ReadAt(tail, size-footerLen); err != nil {
		return nil, err
	}
	if !bytes.Equal(tail[footerLen-8:], mcapMagic) || tail[0] != opFooter {
		return nil, errNotSealed
	}
	p := parser{b: tail[recordHeader:]}
	summaryStart := int64(p.u64()) //nolint:gosec // an offset
	if summaryStart <= 0 || summaryStart > size-footerLen {
		return nil, errNotSealed
	}
	summary := make([]byte, size-footerLen-summaryStart)
	if _, err := f.ReadAt(summary, summaryStart); err != nil {
		return nil, err
	}
	ix := newFileIndex(path)
	ix.size, ix.sealed = size, true
	var attIdx []int64
	var perr error
	records(summary, func(op byte, body []byte, _ int) bool {
		p := parser{b: body}
		switch op {
		case opSchema:
			s, err := parseSchema(body)
			if err == nil {
				ix.schemas[s.id] = &mcap.Schema{ID: s.id, Name: s.name, Encoding: s.encoding, Data: s.data}
			}
		case opChannel:
			c, err := parseChannel(body)
			if err == nil {
				ix.addChannel(c)
			}
		case opChunkIndex:
			c := &chunkInfo{start: p.u64(), end: p.u64(), off: int64(p.u64())} //nolint:gosec // an offset
			p.u64()                                                            // chunk length
			c.indexOffsets = map[uint16]uint64{}
			mp := parser{b: p.take(int(p.u32()))}
			for len(mp.b) > 0 && mp.err == nil {
				id := mp.u16()
				c.indexOffsets[id] = mp.u64()
			}
			c.indexLen = p.u64()
			p.str()
			p.u64()
			c.recordsLen = int64(p.u64()) //nolint:gosec // a size
			if p.err != nil || mp.err != nil {
				perr = errShort
				return false
			}
			ix.chunks = append(ix.chunks, c)
		case opAttachmentIndex:
			off, length := int64(p.u64()), int64(p.u64()) //nolint:gosec // offsets
			p.u64()
			p.u64()
			p.u64()
			if p.str() == IndexAttachment && p.err == nil {
				attIdx = []int64{off, length}
			}
		case opStatistics:
			p.u64()
			p.u16()
			p.u32()
			p.u32()
			p.u32()
			p.u32()
			ix.first, ix.last = p.u64(), p.u64()
		}
		return true
	})
	if perr != nil {
		return nil, perr
	}
	// the message indexes, one read per chunk
	for _, c := range ix.chunks {
		if !messages {
			break
		}
		c.index = map[uint16][]indexEntry{}
		if c.indexLen == 0 {
			continue
		}
		first := ^uint64(0)
		for _, o := range c.indexOffsets {
			first = min(first, o)
		}
		buf := make([]byte, c.indexLen)
		if _, err := f.ReadAt(buf, int64(first)); err != nil { //nolint:gosec // an offset
			return nil, err
		}
		records(buf, func(op byte, body []byte, _ int) bool {
			if op != opMessageIndex {
				return true
			}
			p := parser{b: body}
			id := p.u16()
			es := p.take(int(p.u32()))
			c.index[id] = slices.Grow(c.index[id], len(es)/16)
			for i := 0; i+16 <= len(es); i += 16 {
				c.index[id] = append(c.index[id], indexEntry{le.Uint64(es[i:]), le.Uint64(es[i+8:])})
			}
			return true
		})
	}
	// what the file is, and what it holds
	head := make([]byte, min(size, 64<<10))
	if _, err := f.ReadAt(head, 0); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if bytes.HasPrefix(head, mcapMagic) {
		records(head[len(mcapMagic):], func(op byte, body []byte, _ int) bool {
			if op == opMetadata {
				p := parser{b: body}
				if p.str() == metaFile {
					ix.meta = segmentMetaFrom(p.strMap())
				}
				return false
			}
			return op == opHeader
		})
	}
	if attIdx != nil && attIdx[1] > 0 && attIdx[1] <= maxRecordBytes {
		buf := make([]byte, attIdx[1])
		if _, err := f.ReadAt(buf, attIdx[0]); err == nil {
			records(buf, func(op byte, body []byte, _ int) bool {
				if op == opAttachment {
					if a, err := parseAttachment(body); err == nil && a.name == IndexAttachment {
						var idx pb.HistoryIndex
						if proto.Unmarshal(a.data, &idx) == nil {
							ix.hindex = &idx
						}
					}
				}
				return false
			})
		}
	}
	return ix, nil
}

func (ix *fileIndex) addChannel(c channelRec) {
	enc, compressed := c.encoding, false
	if rest, ok := cutPrefix(enc, zstdPrefix); ok {
		enc, compressed = rest, true
	}
	ci := &chanInfo{id: c.id, schema: ix.schemas[c.schema], topic: c.topic, encoding: enc, meta: c.meta, compressed: compressed}
	if ci.schema == nil {
		ci.schema = &mcap.Schema{ID: c.schema}
	}
	ix.channels[c.id], ix.byTopic[c.topic] = ci, ci
}

func cutPrefix(s, prefix string) (string, bool) {
	if len(s) >= len(prefix) && s[:len(prefix)] == prefix {
		return s[len(prefix):], true
	}
	return s, false
}

// recoverSegment completes a file that was not sealed (the recorder
// stopped while writing it): it keeps every whole record, completes the
// chunk that was being written and returns a writer to seal it with. A
// file without even its magic is removed, and nil returned.
//
// The file is walked record by record: the chunks completed before carry
// their length and are followed by their message index; the one being
// written has placeholders, and its records run to the end of the file.
// The file is cut after the last whole record.
func recoverSegment(path string) (*segmentWriter, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(data, mcapMagic) {
		return nil, os.Remove(path)
	}
	ix := newFileIndex(path)
	w := &segmentWriter{ix: ix, schemaIDs: map[string]uint16{}, nextSchema: 1, nextChan: 1, x: newIndexer()}
	// inner reads the records of a chunk (or a schema or channel outside
	// one) into the index; it returns how far they are whole
	inner := func(c *chunkInfo, recs []byte) int {
		return records(recs, func(op byte, b []byte, off int) bool {
			switch op {
			case opSchema:
				if s, err := parseSchema(b); err == nil {
					ix.schemas[s.id] = &mcap.Schema{ID: s.id, Name: s.name, Encoding: s.encoding, Data: s.data}
					w.schemaIDs[s.name] = s.id
					w.nextSchema = max(w.nextSchema, s.id+1)
				}
			case opChannel:
				if ch, err := parseChannel(b); err == nil {
					ix.addChannel(ch)
					w.nextChan = max(w.nextChan, ch.id+1)
				}
			case opMessage:
				m, err := parseMessage(b)
				if err != nil {
					return false
				}
				if c == nil {
					return true
				}
				if len(c.index) == 0 {
					c.pub0, c.pubKnown = m.pubT, true
				}
				if len(c.index) == 0 || m.logT < c.start {
					c.start = m.logT
				}
				ix.lastPub = m.pubT
				c.index[m.channel] = append(c.index[m.channel], indexEntry{m.logT, uint64(off)}) //nolint:gosec // an offset
				c.end = max(c.end, m.logT)
				if ix.first == 0 || m.logT < ix.first {
					ix.first = m.logT
				}
				ix.last = max(ix.last, m.logT)
				w.seq++
			}
			return true
		})
	}
	base := int64(len(mcapMagic))
	var last *chunkInfo // the last completed chunk, whose message index follows it
	sealed, header := false, false
	whole := base + int64(records(data[base:], func(op byte, b []byte, off int) bool {
		at := base + int64(off)
		switch op {
		case opHeader:
			header = true
		case opMetadata:
			p := parser{b: b}
			if p.str() == metaFile {
				ix.meta = segmentMetaFrom(p.strMap())
				ix.metaOff, ix.metaLen = at, recordHeader+int64(len(b))
			}
		case opSchema, opChannel:
			inner(nil, data[at:at+recordHeader+int64(len(b))])
		case opChunk:
			if len(b) < chunkFixedBody {
				return false
			}
			c := &chunkInfo{off: at, index: map[uint16][]indexEntry{}, indexOffsets: map[uint16]uint64{}}
			c.recordsLen = int64(inner(c, b[chunkFixedBody:]))
			ix.chunks = append(ix.chunks, c)
			last = c
		case opMessageIndex:
			if last != nil && len(b) >= 2 {
				last.indexOffsets[le.Uint16(b)] = uint64(at) //nolint:gosec // an offset
				last.indexLen += uint64(recordHeader + len(b))
			}
		case opAttachment:
			last = nil
		case opDataEnd:
			// sealed but for its summary: what it holds is read again
			sealed = true
			return false
		}
		return true
	}))
	cut := whole
	var open *chunkInfo
	if !sealed && int64(len(data))-whole >= chunkHeaderLen && data[whole] == opChunk {
		// the chunk being written: its records run to the end of the file
		c := &chunkInfo{off: whole, index: map[uint16][]indexEntry{}}
		c.recordsLen = int64(inner(c, data[whole+chunkHeaderLen:]))
		if c.recordsLen > 0 {
			open = c
			ix.chunks = append(ix.chunks, c)
			cut = c.recordsOff() + c.recordsLen
		}
	}
	if sealed {
		// cut before the data end: written again when sealed
		cut = whole
	}
	if !header {
		// cut before its header was whole: it starts again
		cut, open, ix.chunks, ix.metaOff, ix.metaLen = base, nil, nil, 0, 0
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := f.Truncate(cut); err != nil {
		_ = f.Close()
		return nil, err
	}
	if _, err := f.Seek(cut, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, err
	}
	w.f, w.off, w.open, w.flushed = f, cut, open, cut
	ix.flush = w.flush
	w.compress = ix.meta.Compression == "zstd"
	ix.size = cut
	if !header {
		head, md := recHeader(mcapProfile, "hydris"), recMetadata(metaFile, ix.meta.fields())
		ix.metaOff, ix.metaLen = cut+int64(len(head)), int64(len(md))
		if err := w.write(append(head, md...)); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	if open != nil {
		if err := w.closeChunk(); err != nil {
			_ = f.Close()
			return nil, err
		}
	}
	// a completed chunk whose message index was cut short gets it again
	for _, c := range ix.chunks {
		complete := true
		for id := range c.index {
			if _, ok := c.indexOffsets[id]; !ok {
				complete = false
			}
		}
		if complete {
			continue
		}
		offsets := map[uint16]uint64{}
		var out []byte
		start := w.off
		for _, id := range sortedChannels(c.index) {
			offsets[id] = uint64(start) + uint64(len(out)) //nolint:gosec // an offset
			out = append(out, recMessageIndex(id, c.index[id])...)
		}
		if err := w.write(out); err != nil {
			_ = f.Close()
			return nil, err
		}
		c.indexOffsets, c.indexLen = offsets, uint64(len(out))
	}
	return w, nil
}

// ---------------------------------------------------------------------------
// reading

// dictionary is the raw dictionary of the file's compressed chunks after
// the first: its first message, the keyframe it starts with.
func (ix *fileIndex) dictionary() ([]byte, error) {
	if !ix.meta.Dict {
		return nil, nil
	}
	ix.dictOnce.Do(func() {
		if ix.dict != nil {
			return
		}
		f, err := os.Open(ix.path)
		if err != nil {
			ix.dictErr = err
			return
		}
		defer func() { _ = f.Close() }()
		if len(ix.chunks) == 0 {
			ix.dictErr = errors.New("history: no first chunk")
			return
		}
		var kf []byte
		err = ix.readChunk(f, ix.chunks[0], nil, func(_ *chanInfo, m message) bool {
			kf = m.data
			return false
		}, true)
		if err != nil || kf == nil {
			ix.dictErr = fmt.Errorf("history: the keyframe of %s: %v", ix.path, err)
			return
		}
		ix.dict = dictFrom(kf)
	})
	return ix.dict, ix.dictErr
}

// scan calls f with the messages of the channels want selects whose time is
// in [from, to], chunk by chunk, each chunk's in the order written, until f
// returns false. Compressed payloads are decompressed.
func (ix *fileIndex) scan(from, to uint64, want func(*chanInfo) bool, f func(*chanInfo, message) bool) error {
	file, err := os.Open(ix.path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	more := true
	for _, c := range ix.chunks {
		if !more {
			break
		}
		if c.end < from || c.start > to {
			continue
		}
		err := ix.readChunk(file, c, want, func(ci *chanInfo, m message) bool {
			if m.logT < from || m.logT > to {
				return true
			}
			more = f(ci, m)
			return more
		}, false)
		if err != nil {
			return err
		}
	}
	return nil
}

// readChunk reads the messages of the wanted channels of one chunk (all
// with want nil). first: the chunk is the file's first, compressed without
// the dictionary.
//
// A small chunk is read whole. Of a larger one (frames between the
// messages wanted) each run of records wanted is read at once, a record
// reaching to the next one's offset; a compressed message is decoded with
// those before it in the chunk, so those are read too, once.
func (ix *fileIndex) readChunk(file *os.File, c *chunkInfo, want func(*chanInfo) bool, f func(*chanInfo, message) bool, first bool) error {
	if ix.stored != nil {
		return ix.stored.read(file, c, want, f)
	}
	var wanted []indexEntry
	needZ := false
	for id, es := range c.index {
		ci := ix.channels[id]
		if ci == nil || (want != nil && !want(ci)) {
			continue
		}
		wanted = append(wanted, es...)
		needZ = needZ || ci.compressed
	}
	if len(wanted) == 0 {
		return nil
	}
	byOff := func(a, b indexEntry) int { return cmp.Compare(a.off, b.off) }
	slices.SortFunc(wanted, byOff)
	// the compressed messages, in the order of their stream
	var stream []indexEntry
	if needZ {
		for id, es := range c.index {
			if ci := ix.channels[id]; ci != nil && ci.compressed {
				stream = append(stream, es...)
			}
		}
		slices.SortFunc(stream, byOff)
	}

	deliver := func(m message) bool {
		m.chunk = uint64(c.off) //nolint:gosec // an offset
		ci := ix.channels[m.channel]
		return ci == nil || f(ci, m)
	}
	if !needZ {
		// as they are read: a frame is handed on before the next is read
		return ix.readRecords(file, c, wanted, nil, func(_ uint64, m message) bool { return deliver(m) })
	}
	msgs := make(map[uint64]message, len(wanted)+len(stream))
	if err := ix.readRecords(file, c, wanted, stream, func(off uint64, m message) bool {
		msgs[off] = m
		return true
	}); err != nil {
		return err
	}
	// the payloads of the wanted compressed messages, by offset
	payloads := map[uint64][]byte{}
	if err := ix.decompress(stream, wanted, msgs, payloads, first); err != nil {
		return err
	}
	for _, e := range wanted {
		m, ok := msgs[e.off]
		if !ok {
			return nil // the end of a chunk cut short
		}
		if ci := ix.channels[m.channel]; ci != nil && ci.compressed {
			p, ok := payloads[e.off]
			if !ok {
				continue
			}
			m.data = p
		}
		if !deliver(m) {
			return nil
		}
	}
	return nil
}

// Records wanted readGap or less apart are read at once, what lies
// between them read along, up to readRun bytes: not much more than is
// needed is read before it is handed on (a frame before the next).
const (
	readGap = 32 << 10
	readRun = 256 << 10
)

// readRecords reads the message records at the offsets of wanted and
// stream (both by offset) of a chunk, and calls f with each in offset
// order until it returns false. A chunk cut short ends early.
func (ix *fileIndex) readRecords(file *os.File, c *chunkInfo, wanted, stream []indexEntry, f func(off uint64, m message) bool) error {
	need := make([]uint64, 0, len(wanted)+len(stream))
	for i, j := 0, 0; i < len(wanted) || j < len(stream); {
		switch {
		case j == len(stream) || (i < len(wanted) && wanted[i].off < stream[j].off):
			need = append(need, wanted[i].off)
			i++
		case i == len(wanted) || stream[j].off < wanted[i].off:
			need = append(need, stream[j].off)
			j++
		default:
			need = append(need, wanted[i].off)
			i, j = i+1, j+1
		}
	}
	// parse hands on the records at offs of buf, which starts at base;
	// false: cut short, or f is done
	parse := func(buf []byte, base uint64, offs []uint64) bool {
		for _, off := range offs {
			o := off - base
			if o+recordHeader > uint64(len(buf)) {
				return false
			}
			n := le.Uint64(buf[o+1:])
			if buf[o] != opMessage || o+recordHeader+n > uint64(len(buf)) {
				return false
			}
			m, err := parseMessage(buf[o+recordHeader : o+recordHeader+n])
			if err != nil {
				continue
			}
			if !f(off, m) {
				return false
			}
		}
		return true
	}
	read := func(from, to uint64) ([]byte, error) {
		buf := make([]byte, to-from)
		n, err := file.ReadAt(buf, c.recordsOff()+int64(from)) //nolint:gosec // an offset
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		return buf[:n], nil
	}
	if c.recordsLen <= wholeChunk {
		buf, err := read(0, uint64(c.recordsLen)) //nolint:gosec // a size
		if err != nil {
			return err
		}
		parse(buf, 0, need)
		return nil
	}
	// where each record ends: where the next begins, of all the chunk's
	var all []uint64
	for _, es := range c.index {
		for _, e := range es {
			all = append(all, e.off)
		}
	}
	slices.Sort(all)
	end := func(off uint64) uint64 {
		i, _ := slices.BinarySearch(all, off+1)
		if i < len(all) {
			return all[i]
		}
		return uint64(c.recordsLen) //nolint:gosec // a size
	}
	for i := 0; i < len(need); {
		j, to := i+1, end(need[i])
		for j < len(need) && need[j] <= to+readGap && end(need[j])-need[i] <= readRun {
			to = end(need[j])
			j++
		}
		buf, err := read(need[i], to)
		if err != nil {
			return err
		}
		if !parse(buf, need[i], need[i:j]) {
			return nil
		}
		i = j
	}
	return nil
}

// decompress decodes a chunk's compressed stream, the messages of stream
// read in msgs, into payloads: those of the wanted offsets. A stream cut
// short gives what it holds.
func (ix *fileIndex) decompress(stream, wanted []indexEntry, msgs map[uint64]message, payloads map[uint64][]byte, first bool) error {
	var z bytes.Buffer
	for _, e := range stream {
		m, ok := msgs[e.off]
		if !ok {
			break // the end of a chunk cut short
		}
		z.Write(m.data)
	}
	var dict []byte
	if !first {
		var err error
		if dict, err = ix.dictionary(); err != nil {
			return err
		}
	}
	pool := ix.decoders
	if len(dict) == 0 {
		pool = &plainDecoders
	}
	dec, err := pool.get(dict, &z)
	if err != nil {
		return err
	}
	defer pool.put(dec)
	isWanted := make(map[uint64]bool, len(wanted))
	for _, e := range wanted {
		isWanted[e.off] = true
	}
	br := byteReader{r: dec}
	for _, e := range stream {
		n, err := binary.ReadUvarint(&br)
		if err != nil {
			break
		}
		if !isWanted[e.off] {
			if _, err := io.CopyN(io.Discard, dec, int64(n)); err != nil { //nolint:gosec // a size
				break
			}
			continue
		}
		p := make([]byte, n)
		if _, err := io.ReadFull(dec, p); err != nil {
			break
		}
		payloads[e.off] = p
	}
	return nil
}

// decoderPool keeps the decoders of one dictionary (none: plainDecoders)
// for the next chunk: a decoder's buffers are reused instead of made anew
// for every chunk read. What is pooled goes with the garbage collector.
type decoderPool struct{ p sync.Pool }

var plainDecoders decoderPool

func (d *decoderPool) get(dict []byte, r io.Reader) (*zstd.Decoder, error) {
	if dec, ok := d.p.Get().(*zstd.Decoder); ok {
		if err := dec.Reset(r); err == nil {
			return dec, nil
		}
		dec.Close()
	}
	opts := []zstd.DOption{zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(256 << 20)}
	if len(dict) > 0 {
		opts = append(opts, zstd.WithDecoderDictRaw(dictID, dict))
	}
	return zstd.NewReader(r, opts...)
}

func (d *decoderPool) put(dec *zstd.Decoder) {
	// what it holds of the stream is let go
	if dec.Reset(nil) == nil {
		d.p.Put(dec)
	}
}

type byteReader struct {
	r io.Reader
	b [1]byte
}

func (b *byteReader) ReadByte() (byte, error) {
	_, err := io.ReadFull(b.r, b.b[:])
	return b.b[0], err
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedChannels[V any](m map[uint16]V) []uint16 {
	ids := make([]uint16, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
