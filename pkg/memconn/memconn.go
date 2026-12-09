// Package memconn is an in-process network: a net.Listener whose connections
// are net.Pipe pairs.
//
// It replaces grpc's test/bufconn for the engine's builtin listener. bufconn
// can leave a connection permanently timed out: SetReadDeadline stops the old
// deadline timer, but a timer that already fired and waits for the pipe lock
// still marks the pipe timed out after the deadline was cleared. net/http sets
// a deadline in the past and clears it after every request to abort its
// background read, so under scheduling delays (a phone throttled while asleep)
// that stale timeout eventually lands. The server then takes it for a dead
// client and cancels the connection's context, and every later request on
// that keep-alive connection fails with "context canceled".
//
// net.Pipe's deadlines handle that race. Its connections are unbuffered: a
// Write returns once the other end has read it.
package memconn

import (
	"context"
	"net"
	"sync"
)

// Listener accepts connections made with Dial or DialContext.
type Listener struct {
	ch        chan net.Conn
	done      chan struct{}
	closeOnce sync.Once
}

// Listen returns a Listener.
func Listen() *Listener {
	return &Listener{ch: make(chan net.Conn), done: make(chan struct{})}
}

// Accept waits for a connection, or for the listener to close.
func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

// Close stops the listener. Connections already made stay open.
func (l *Listener) Close() error {
	l.closeOnce.Do(func() { close(l.done) })
	return nil
}

func (l *Listener) Addr() net.Addr { return addr{} }

// Dial connects to the listener.
func (l *Listener) Dial() (net.Conn, error) { return l.DialContext(context.Background()) }

// DialContext connects to the listener, waiting until it accepts, ctx ends,
// or it closes.
func (l *Listener) DialContext(ctx context.Context) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.ch <- server:
		return client, nil
	case <-ctx.Done():
		_ = client.Close()
		return nil, ctx.Err()
	case <-l.done:
		_ = client.Close()
		return nil, net.ErrClosed
	}
}

type addr struct{}

func (addr) Network() string { return "memconn" }
func (addr) String() string  { return "memconn" }
