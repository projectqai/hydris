package view

import "bytes"

// cotSplitter cuts a TAK stream into whole CoT events. TCP keeps no message
// boundaries: one read can carry several events, as ATAK sends its markers
// in a burst on connect, or end in the middle of one.
type cotSplitter struct {
	pending []byte
}

var cotEventEnd = []byte("</event>")

// maxPendingCoT bounds what is held while waiting for an event's end. A
// peer sending more than that without one is not speaking CoT.
const maxPendingCoT = 1 << 20

// feed adds p and returns every event it completed, each its own copy.
func (s *cotSplitter) feed(p []byte) [][]byte {
	s.pending = append(s.pending, p...)
	var events [][]byte
	for {
		i := bytes.Index(s.pending, cotEventEnd)
		if i < 0 {
			break
		}
		end := i + len(cotEventEnd)
		if ev := bytes.TrimSpace(s.pending[:end]); len(ev) > 0 {
			events = append(events, append([]byte(nil), ev...))
		}
		s.pending = s.pending[end:]
	}
	if len(s.pending) > maxPendingCoT {
		s.pending = nil
	}
	if len(s.pending) == 0 {
		s.pending = nil
	}
	return events
}
