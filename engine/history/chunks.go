package history

// Chunks of MCAP files, decompressed by the history itself rather than by
// a lexer per chunk: the mcap lexer starts a zstd stream decoder (its
// goroutines and window) for every chunk it opens, and allocates every
// record anew. Here one zstd decoder serves every chunk (DecodeAll is safe
// for concurrent use), the records go into a buffer the caller may reuse,
// and messages are read out of it in place (records, parseMessage).

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sync"

	"github.com/foxglove/mcap/go/mcap"
	"github.com/klauspost/compress/zstd"
	"github.com/pierrec/lz4/v4"
)

var chunkZstd = sync.OnceValues(func() (*zstd.Decoder, error) {
	return zstd.NewReader(nil, zstd.WithDecoderConcurrency(0), zstd.WithDecoderMaxMemory(maxChunkBytes))
})

var chunkLZ4 = sync.Pool{New: func() any { return lz4.NewReader(nil) }}

var errChunkCRC = errors.New("history: chunk CRC mismatch")

// chunkRecords is the records of a chunk record (its body, as a lexer
// emits it). A compressed chunk is decompressed into *buf, which is grown
// when too small and may be reused once the records are no longer needed;
// an uncompressed one's records are body's. check: the records' CRC is
// checked when the chunk has one.
func chunkRecords(body []byte, buf *[]byte, check bool) ([]byte, error) {
	c, err := mcap.ParseChunk(body)
	if err != nil {
		return nil, err
	}
	if c.UncompressedSize > maxChunkBytes {
		return nil, fmt.Errorf("history: chunk of %d bytes uncompressed", c.UncompressedSize)
	}
	size := int(c.UncompressedSize) //nolint:gosec // bounded
	var out []byte
	switch c.Compression {
	case "":
		out = c.Records
	case "zstd":
		d, err := chunkZstd()
		if err != nil {
			return nil, err
		}
		if cap(*buf) < size {
			*buf = make([]byte, 0, size)
		}
		out, err = d.DecodeAll(c.Records, (*buf)[:0])
		if err != nil {
			return nil, err
		}
		if cap(out) > cap(*buf) {
			*buf = out[:0]
		}
	case "lz4":
		if cap(*buf) < size {
			*buf = make([]byte, 0, size)
		}
		out = (*buf)[:size]
		r := chunkLZ4.Get().(*lz4.Reader)
		r.Reset(bytes.NewReader(c.Records))
		_, err := io.ReadFull(r, out)
		r.Reset(nil)
		chunkLZ4.Put(r)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("history: chunk compression %q not supported", c.Compression)
	}
	if len(out) != size {
		return nil, fmt.Errorf("history: chunk of %d bytes, %d said", len(out), size)
	}
	if check && c.UncompressedCRC != 0 && crc32.ChecksumIEEE(out) != c.UncompressedCRC {
		return nil, errChunkCRC
	}
	return out, nil
}

// chunkMessages appends the messages of a chunk's records to msgs, their
// data in recs. A record cut short ends them.
func chunkMessages(recs []byte, msgs []mcap.Message, declare func(op byte, body []byte)) []mcap.Message {
	records(recs, func(op byte, body []byte, _ int) bool {
		switch op {
		case opMessage:
			m, err := parseMessage(body)
			if err == nil {
				msgs = append(msgs, mcap.Message{ChannelID: m.channel, LogTime: m.logT, PublishTime: m.pubT, Data: m.data})
			}
		case opSchema, opChannel:
			if declare != nil {
				declare(op, body)
			}
		}
		return true
	})
	return msgs
}
