package history

// MCAP records, as the recorder writes and reads them itself (see
// segment.go): the mcap library's writer holds a chunk in memory until it
// is complete, the recorder writes each message to the file as it comes.
// Layouts per https://mcap.dev/spec, little endian.

import (
	"encoding/binary"
	"errors"
	"math"
)

var mcapMagic = []byte{0x89, 'M', 'C', 'A', 'P', 0x30, '\r', '\n'}

const (
	opHeader          = 0x01
	opFooter          = 0x02
	opSchema          = 0x03
	opChannel         = 0x04
	opMessage         = 0x05
	opChunk           = 0x06
	opMessageIndex    = 0x07
	opChunkIndex      = 0x08
	opAttachment      = 0x09
	opAttachmentIndex = 0x0A
	opStatistics      = 0x0B
	opMetadata        = 0x0C
	opMetadataIndex   = 0x0D
	opSummaryOffset   = 0x0E
	opDataEnd         = 0x0F

	// recordHeader is a record's opcode and length
	recordHeader = 9
	// placeholder fills the fields of an open chunk's header that are only
	// known once it is complete. A chunk records length past the end of the
	// file makes a reader take the end of the file as the chunk's end.
	placeholder = math.MaxUint64
)

var le = binary.LittleEndian

func appendString(b []byte, s string) []byte {
	b = le.AppendUint32(b, uint32(len(s))) //nolint:gosec // short
	return append(b, s...)
}

func appendMap(b []byte, m map[string]string, keys []string) []byte {
	var body []byte
	for _, k := range keys {
		body = appendString(body, k)
		body = appendString(body, m[k])
	}
	b = le.AppendUint32(b, uint32(len(body))) //nolint:gosec // small
	return append(b, body...)
}

func appendRecord(b []byte, op byte, body []byte) []byte {
	b = append(b, op)
	b = le.AppendUint64(b, uint64(len(body)))
	return append(b, body...)
}

func recHeader(profile, library string) []byte {
	return appendRecord(nil, opHeader, appendString(appendString(nil, profile), library))
}

func recSchema(id uint16, name, encoding string, data []byte) []byte {
	b := le.AppendUint16(nil, id)
	b = appendString(b, name)
	b = appendString(b, encoding)
	b = le.AppendUint32(b, uint32(len(data))) //nolint:gosec // a descriptor
	b = append(b, data...)
	return appendRecord(nil, opSchema, b)
}

func recChannel(id, schema uint16, topic, encoding string, meta map[string]string) []byte {
	b := le.AppendUint16(nil, id)
	b = le.AppendUint16(b, schema)
	b = appendString(b, topic)
	b = appendString(b, encoding)
	b = appendMap(b, meta, sortedKeys(meta))
	return appendRecord(nil, opChannel, b)
}

// messageBody is the length of a message record's fixed fields
const messageBody = 2 + 4 + 8 + 8

func appendMessage(b []byte, channel uint16, seq uint32, logT, pubT uint64, data []byte) []byte {
	b = append(b, opMessage)
	b = le.AppendUint64(b, uint64(messageBody+len(data)))
	b = le.AppendUint16(b, channel)
	b = le.AppendUint32(b, seq)
	b = le.AppendUint64(b, logT)
	b = le.AppendUint64(b, pubT)
	return append(b, data...)
}

// chunkHeader is an uncompressed chunk's record up to its records: its
// length, end, size and records length placeholders until patchChunk.
func chunkHeader(start uint64) []byte {
	b := append([]byte(nil), opChunk)
	b = le.AppendUint64(b, placeholder) // record length
	b = le.AppendUint64(b, start)
	b = le.AppendUint64(b, placeholder) // end
	b = le.AppendUint64(b, placeholder) // uncompressed size
	b = le.AppendUint32(b, 0)           // crc: not computed
	b = appendString(b, "")             // compression: none
	b = le.AppendUint64(b, placeholder) // records length
	return b
}

const (
	chunkHeaderLen = 1 + 8 + 8 + 8 + 8 + 4 + 4 + 8
	// offsets of the patched fields from the chunk record's start
	chunkLenAt     = 1
	chunkEndAt     = 1 + 8 + 8
	chunkSizeAt    = chunkEndAt + 8
	chunkRecLenAt  = chunkSizeAt + 8 + 4 + 4
	chunkFixedBody = chunkHeaderLen - recordHeader
)

// chunkPatch is what completes a chunk's header: the values for its
// placeholders, each at its offset from the chunk record's start.
func chunkPatch(end, recordsLen uint64) (at []int64, vals [][]byte) {
	return []int64{chunkLenAt, chunkEndAt, chunkSizeAt, chunkRecLenAt}, [][]byte{
		le.AppendUint64(nil, chunkFixedBody+recordsLen),
		le.AppendUint64(nil, end),
		le.AppendUint64(nil, recordsLen),
		le.AppendUint64(nil, recordsLen),
	}
}

type indexEntry struct{ t, off uint64 }

func recMessageIndex(channel uint16, entries []indexEntry) []byte {
	b := le.AppendUint16(nil, channel)
	b = le.AppendUint32(b, uint32(16*len(entries))) //nolint:gosec // a chunk's messages
	for _, e := range entries {
		b = le.AppendUint64(b, e.t)
		b = le.AppendUint64(b, e.off)
	}
	return appendRecord(nil, opMessageIndex, b)
}

func recChunkIndex(c *chunkInfo, indexOffsets map[uint16]uint64, indexLen uint64) []byte {
	b := le.AppendUint64(nil, c.start)
	b = le.AppendUint64(b, c.end)
	b = le.AppendUint64(b, uint64(c.off))            //nolint:gosec // a file offset
	b = le.AppendUint64(b, uint64(c.recordLength())) //nolint:gosec // a file offset
	var m []byte
	for _, id := range sortedChannels(indexOffsets) {
		m = le.AppendUint16(m, id)
		m = le.AppendUint64(m, indexOffsets[id])
	}
	b = le.AppendUint32(b, uint32(len(m))) //nolint:gosec // small
	b = append(b, m...)
	b = le.AppendUint64(b, indexLen)
	b = appendString(b, "")
	b = le.AppendUint64(b, uint64(c.recordsLen)) //nolint:gosec // a file offset
	b = le.AppendUint64(b, uint64(c.recordsLen)) //nolint:gosec // a file offset
	return appendRecord(nil, opChunkIndex, b)
}

// recAttachment is an attachment record (without a crc).
func recAttachment(t uint64, name, mediaType string, data []byte) []byte {
	b := le.AppendUint64(nil, t)
	b = le.AppendUint64(b, t)
	b = appendString(b, name)
	b = appendString(b, mediaType)
	b = le.AppendUint64(b, uint64(len(data)))
	b = append(b, data...)
	b = le.AppendUint32(b, 0)
	return appendRecord(nil, opAttachment, b)
}

func recAttachmentIndex(off, length int64, t uint64, name, mediaType string, size int64) []byte {
	b := le.AppendUint64(nil, uint64(off)) //nolint:gosec // a file offset
	b = le.AppendUint64(b, uint64(length)) //nolint:gosec // a file offset
	b = le.AppendUint64(b, t)
	b = le.AppendUint64(b, t)
	b = le.AppendUint64(b, uint64(size)) //nolint:gosec // a size
	b = appendString(b, name)
	b = appendString(b, mediaType)
	return appendRecord(nil, opAttachmentIndex, b)
}

type attachmentRec struct {
	name, mediaType string
	data            []byte
}

func parseAttachment(body []byte) (attachmentRec, error) {
	p := parser{b: body}
	p.u64()
	p.u64()
	a := attachmentRec{name: p.str(), mediaType: p.str()}
	n := p.u64()
	if n > uint64(len(p.b)) {
		return a, errShort
	}
	a.data = p.take(int(n)) //nolint:gosec // bounded
	return a, p.err
}

func recMetadata(name string, m map[string]string) []byte {
	return appendRecord(nil, opMetadata, appendMap(appendString(nil, name), m, sortedKeys(m)))
}

func recMetadataIndex(off, length int64, name string) []byte {
	b := le.AppendUint64(nil, uint64(off)) //nolint:gosec // a file offset
	b = le.AppendUint64(b, uint64(length)) //nolint:gosec // a file offset
	b = appendString(b, name)
	return appendRecord(nil, opMetadataIndex, b)
}

func recStatistics(s *fileIndex) []byte {
	var msgs uint64
	counts := map[uint16]uint64{}
	for _, c := range s.chunks {
		for id, es := range c.index {
			counts[id] += uint64(len(es))
			msgs += uint64(len(es))
		}
	}
	b := le.AppendUint64(nil, msgs)
	b = le.AppendUint16(b, uint16(len(s.schemas)))  //nolint:gosec // few
	b = le.AppendUint32(b, uint32(len(s.channels))) //nolint:gosec // few
	b = le.AppendUint32(b, 1)                       // the index; artifacts are messages
	b = le.AppendUint32(b, 1)                       // the hydris metadata
	b = le.AppendUint32(b, uint32(len(s.chunks)))   //nolint:gosec // few
	b = le.AppendUint64(b, s.first)                 //
	b = le.AppendUint64(b, s.last)                  //
	var m []byte
	for _, id := range sortedChannels(counts) {
		m = le.AppendUint16(m, id)
		m = le.AppendUint64(m, counts[id])
	}
	b = le.AppendUint32(b, uint32(len(m))) //nolint:gosec // small
	b = append(b, m...)
	return appendRecord(nil, opStatistics, b)
}

func recSummaryOffset(op byte, start, length int64) []byte {
	b := []byte{op}
	b = le.AppendUint64(b, uint64(start))  //nolint:gosec // a file offset
	b = le.AppendUint64(b, uint64(length)) //nolint:gosec // a file offset
	return appendRecord(nil, opSummaryOffset, b)
}

func recDataEnd() []byte { return appendRecord(nil, opDataEnd, le.AppendUint32(nil, 0)) }

func recFooter(summaryStart, summaryOffsetStart int64) []byte {
	b := le.AppendUint64(nil, uint64(summaryStart))    //nolint:gosec // a file offset
	b = le.AppendUint64(b, uint64(summaryOffsetStart)) //nolint:gosec // a file offset
	b = le.AppendUint32(b, 0)
	return appendRecord(nil, opFooter, b)
}

// footerLen is the footer record and the closing magic
const footerLen = recordHeader + 8 + 8 + 4 + 8

// ---------------------------------------------------------------------------
// parsing

var errShort = errors.New("mcap: record cut short")

type parser struct {
	b   []byte
	err error
}

func (p *parser) take(n int) []byte {
	if p.err != nil || n < 0 || len(p.b) < n {
		p.err = errShort
		return nil
	}
	out := p.b[:n]
	p.b = p.b[n:]
	return out
}

func (p *parser) u16() uint16 {
	if b := p.take(2); b != nil {
		return le.Uint16(b)
	}
	return 0
}

func (p *parser) u32() uint32 {
	if b := p.take(4); b != nil {
		return le.Uint32(b)
	}
	return 0
}

func (p *parser) u64() uint64 {
	if b := p.take(8); b != nil {
		return le.Uint64(b)
	}
	return 0
}

func (p *parser) str() string {
	n := p.u32()
	return string(p.take(int(n)))
}

func (p *parser) bytes32() []byte { return p.take(int(p.u32())) }

func (p *parser) strMap() map[string]string {
	body := p.take(int(p.u32()))
	q := parser{b: body}
	m := map[string]string{}
	for len(q.b) > 0 && q.err == nil {
		k := q.str()
		m[k] = q.str()
	}
	if q.err != nil && p.err == nil {
		p.err = q.err
	}
	return m
}

type message struct {
	channel uint16
	logT    uint64
	pubT    uint64
	data    []byte
	// chunk is the offset of the chunk holding it, as read
	chunk uint64
}

func parseMessage(body []byte) (message, error) {
	p := parser{b: body}
	m := message{channel: p.u16()}
	p.u32()
	m.logT, m.pubT = p.u64(), p.u64()
	m.data = p.b
	return m, p.err
}

type schemaRec struct {
	id             uint16
	name, encoding string
	data           []byte
}

func parseSchema(body []byte) (schemaRec, error) {
	p := parser{b: body}
	s := schemaRec{id: p.u16(), name: p.str(), encoding: p.str()}
	s.data = append([]byte(nil), p.bytes32()...)
	return s, p.err
}

type channelRec struct {
	id, schema      uint16
	topic, encoding string
	meta            map[string]string
}

func parseChannel(body []byte) (channelRec, error) {
	p := parser{b: body}
	c := channelRec{id: p.u16(), schema: p.u16(), topic: p.str(), encoding: p.str()}
	c.meta = p.strMap()
	return c, p.err
}

// records walks the records of b, a sequence of them, until f returns
// false. off is each record's offset in b. A record cut short ends the
// walk: what comes before it is whole.
func records(b []byte, f func(op byte, body []byte, off int) bool) (end int) {
	pos := 0
	for len(b)-pos >= recordHeader {
		n := le.Uint64(b[pos+1:])
		if n > uint64(len(b)-pos-recordHeader) {
			break
		}
		if !f(b[pos], b[pos+recordHeader:pos+recordHeader+int(n)], pos) { //nolint:gosec // bounded
			return pos
		}
		pos += recordHeader + int(n) //nolint:gosec // bounded
	}
	return pos
}
