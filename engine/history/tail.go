package history

// The tail of a stored file that was scanned (a foreign file, or one of
// ours without an index). The file's data section is kept as it came; what
// reads it is written after it, and a summary of the whole after that, so
// that it stays one MCAP file that opens on its own:
//
//	the file's data section, up to its DataEnd (or its last whole record)
//	attachments  hydris/keyframe/<k>  world.EntityChangeBatch: the keyframe
//	                                  view k starts at
//	             hydris/entities      world.EntityChangeBatch: the entities
//	                                  of its channels and its recording
//	             hydris/index         world.HistoryIndex: its views, chunks,
//	                                  keyframes, citations, timeline
//	DataEnd
//	summary      the file's own summary records (its schemas, channels,
//	             chunk, attachment and metadata indexes, statistics), and
//	             the indexes of the attachments above; of a file without a
//	             summary (cut short), the schemas, channels and attachments
//	             the scan found
//	footer       (no summary offsets)
//
// The scan writes the attachments to a file of their own as the file
// arrives (tailWriter); finishStored puts them in place once it is whole.
// A file cut short before its footer is not read (errNeedsIndex).

import (
	"bufio"
	"errors"
	"io"
	"os"
	"strings"

	"github.com/foxglove/mcap/go/mcap"
	"google.golang.org/protobuf/proto"
)

// Attachments of a scanned stored file, besides its index.
const (
	storedKeyframeAtt = "hydris/keyframe/"
	storedEntitiesAtt = "hydris/entities"
)

// isTailAtt says whether an attachment is one an import writes into a
// tail, now or before: where such attachments start, the data of the file
// as it came ends.
func isTailAtt(name string) bool {
	return name == IndexAttachment || name == storedEntitiesAtt || name == "hydris/stored" ||
		strings.HasPrefix(name, storedKeyframeAtt) || strings.HasPrefix(name, IndexAttachment+"/")
}

// dataAtt is an attachment of a file's data section, as a scan found it.
type dataAtt struct {
	name, mediaType string
	logT, createT   uint64
	off, len, size  int64
}

// tailAtt is an attachment written to a tail: its record's place in it.
type tailAtt struct {
	name, mediaType string
	off, len        int64 // of its record, in the tail
	size            int64 // of its data
}

// tailWriter writes the attachments of a stored file's tail to a file of
// their own.
type tailWriter struct {
	path string
	f    *os.File
	bw   *bufio.Writer
	off  int64
	atts []tailAtt
	err  error
}

func newTailWriter(path string) (*tailWriter, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &tailWriter{path: path, f: f, bw: bufio.NewWriterSize(f, 1<<20)}, nil
}

func (w *tailWriter) attach(name, mediaType string, data []byte) {
	if w.err != nil {
		return
	}
	rec := recAttachment(0, name, mediaType, data)
	if _, err := w.bw.Write(rec); err != nil {
		w.err = err
		return
	}
	w.atts = append(w.atts, tailAtt{name: name, mediaType: mediaType, off: w.off, len: int64(len(rec)), size: int64(len(data))})
	w.off += int64(len(rec))
}

func (w *tailWriter) attachProto(name, mediaType string, m proto.Message) {
	data, err := proto.Marshal(m)
	if err != nil {
		w.err = errors.Join(w.err, err)
		return
	}
	w.attach(name, mediaType, data)
}

// close closes the tail's file.
func (w *tailWriter) close() error {
	return errors.Join(w.err, w.bw.Flush(), w.f.Close())
}

// finishStored cuts the file at path where its data section ends
// (t.DataEnd), and writes after it the tail's attachments, a DataEnd, the
// summary and the footer. A file without a summary of its own (cut short)
// gets one of its schemas and channels, as the scan found them. The tail's
// file is removed.
func finishStored(path string, t *storedTable, tail *tailWriter) error {
	dataEnd := t.DataEnd
	defer func() { _ = os.Remove(tail.path) }()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	orig, err := summaryRecords(f, dataEnd)
	if err != nil {
		return err
	}
	if err := f.Truncate(dataEnd); err != nil {
		return err
	}
	if _, err := f.Seek(dataEnd, io.SeekStart); err != nil {
		return err
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	tf, err := os.Open(tail.path)
	if err != nil {
		return err
	}
	_, err = io.Copy(bw, tf)
	_ = tf.Close()
	if err != nil {
		return err
	}
	if _, err := bw.Write(recDataEnd()); err != nil {
		return err
	}
	summaryStart := dataEnd + tail.off + int64(len(recDataEnd()))
	var summary []byte
	atts := uint32(len(tail.atts)) //nolint:gosec // few
	if len(orig) == 0 {
		for _, sc := range t.Schemas {
			summary = append(summary, recSchema(sc.ID, sc.Name, sc.Encoding, sc.Data)...)
		}
		for _, c := range t.Channels {
			summary = append(summary, recChannel(c.ID, c.Schema, c.Topic, c.Encoding, c.Meta)...)
		}
		for _, a := range t.Atts {
			if a.off+a.len <= dataEnd {
				summary = append(summary, recAttachmentIndexOf(a)...)
			}
		}
	}
	var stats *mcap.Statistics
	records(orig, func(op byte, body []byte, _ int) bool {
		switch op {
		case opStatistics:
			stats, _ = mcap.ParseStatistics(body)
		case opSummaryOffset:
			// none: they would point into the summary written before
		case opAttachmentIndex, opMetadataIndex:
			// of what is kept: not of a tail written before
			if len(body) >= 8 && int64(le.Uint64(body)) < dataEnd { //nolint:gosec // an offset
				if op == opAttachmentIndex {
					atts++
				}
				summary = appendRecord(summary, op, body)
			}
		default:
			summary = appendRecord(summary, op, body)
		}
		return true
	})
	if stats != nil {
		// what it counts, with the attachments as they are now
		stats.AttachmentCount = atts
		summary = append(summary, recStatisticsOf(stats)...)
	}
	for _, a := range tail.atts {
		summary = append(summary, recAttachmentIndex(dataEnd+a.off, a.len, 0, a.name, a.mediaType, a.size)...)
	}
	summary = append(summary, recFooter(summaryStart, 0)...)
	summary = append(summary, mcapMagic...)
	if _, err := bw.Write(summary); err != nil {
		return err
	}
	return bw.Flush()
}

// summaryRecords are the records of the summary section of the file f,
// whose data section ends at dataEnd; none when it has no footer, or a
// summary not after its data.
func summaryRecords(f *os.File, dataEnd int64) ([]byte, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	size := st.Size()
	if size < dataEnd+footerLen {
		return nil, nil
	}
	tail := make([]byte, footerLen) // the footer and the closing magic
	if _, err := f.ReadAt(tail, size-int64(len(tail))); err != nil {
		return nil, err
	}
	if string(tail[footerLen-len(mcapMagic):]) != string(mcapMagic) || tail[0] != opFooter {
		return nil, nil
	}
	start := int64(le.Uint64(tail[recordHeader:]))     //nolint:gosec // an offset
	offsets := int64(le.Uint64(tail[recordHeader+8:])) //nolint:gosec // an offset
	end := size - int64(len(tail))
	if offsets > 0 && offsets < end {
		end = offsets
	}
	if start <= dataEnd || start >= end || end-start > maxRecordBytes {
		return nil, nil
	}
	b := make([]byte, end-start)
	if _, err := f.ReadAt(b, start); err != nil {
		return nil, err
	}
	return b, nil
}

func recAttachmentIndexOf(a dataAtt) []byte {
	b := le.AppendUint64(nil, uint64(a.off)) //nolint:gosec // a file offset
	b = le.AppendUint64(b, uint64(a.len))    //nolint:gosec // a length
	b = le.AppendUint64(b, a.logT)
	b = le.AppendUint64(b, a.createT)
	b = le.AppendUint64(b, uint64(a.size)) //nolint:gosec // a size
	b = appendString(b, a.name)
	b = appendString(b, a.mediaType)
	return appendRecord(nil, opAttachmentIndex, b)
}

func recStatisticsOf(s *mcap.Statistics) []byte {
	b := le.AppendUint64(nil, s.MessageCount)
	b = le.AppendUint16(b, s.SchemaCount)
	b = le.AppendUint32(b, s.ChannelCount)
	b = le.AppendUint32(b, s.AttachmentCount)
	b = le.AppendUint32(b, s.MetadataCount)
	b = le.AppendUint32(b, s.ChunkCount)
	b = le.AppendUint64(b, s.MessageStartTime)
	b = le.AppendUint64(b, s.MessageEndTime)
	var m []byte
	for _, id := range sortedChannels(s.ChannelMessageCounts) {
		m = le.AppendUint16(m, id)
		m = le.AppendUint64(m, s.ChannelMessageCounts[id])
	}
	b = le.AppendUint32(b, uint32(len(m))) //nolint:gosec // small
	b = append(b, m...)
	return appendRecord(nil, opStatistics, b)
}
