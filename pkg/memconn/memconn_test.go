package memconn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"golang.org/x/net/nettest"
)

func pair(t *testing.T) (client, server net.Conn) {
	t.Helper()
	l := Listen()
	t.Cleanup(func() { _ = l.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err == nil {
			accepted <- c
		}
	}()
	c, err := l.Dial()
	if err != nil {
		t.Fatal(err)
	}
	return c, <-accepted
}

func TestConformance(t *testing.T) {
	nettest.TestConn(t, func() (c1, c2 net.Conn, stop func(), err error) {
		l := Listen()
		accepted := make(chan net.Conn, 1)
		go func() {
			c, err := l.Accept()
			if err == nil {
				accepted <- c
			}
		}()
		c1, err = l.Dial()
		if err != nil {
			return nil, nil, nil, err
		}
		c2 = <-accepted
		return c1, c2, func() { _ = c1.Close(); _ = c2.Close(); _ = l.Close() }, nil
	})
}

// net/http aborts its background read with a deadline in the past and then
// clears it. A Read on the empty pipe afterwards must block, not time out.
// bufconn fails this now and then: its timer for the past deadline can run
// after the clear and mark the pipe timed out.
func TestClearedDeadlineStaysCleared(t *testing.T) {
	c, _ := pair(t)
	deadlines := []func() time.Time{
		func() time.Time { return time.Unix(1, 0) },                       // net/http's abort
		func() time.Time { return time.Now().Add(20 * time.Microsecond) }, // a timer about to fire
	}
	for i := 0; i < 20000; i++ {
		_ = c.SetReadDeadline(deadlines[i%2]())
		_ = c.SetReadDeadline(time.Time{})
		time.Sleep(time.Duration(i%3) * 10 * time.Microsecond)
		done := make(chan error, 1)
		go func() { _, err := c.Read(make([]byte, 1)); done <- err }()
		select {
		case err := <-done:
			t.Fatalf("round %d: Read returned %v after the deadline was cleared", i, err)
		case <-time.After(100 * time.Microsecond):
		}
		_ = c.SetReadDeadline(time.Unix(1, 0)) // end the pending Read
		if err := <-done; !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("round %d: Read ended with %v, want a deadline error", i, err)
		}
	}
}

// Many requests on one keep-alive connection: none may see its context
// cancelled, as one did when the builtin listener was a bufconn.
func TestHTTPKeepAliveContextsStayLive(t *testing.T) {
	l := Listen()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.Context().Err(); err != nil {
			http.Error(w, err.Error(), 499)
			return
		}
		_, _ = io.WriteString(w, "ok")
	})}
	go func() { _ = srv.Serve(l) }()
	defer func() { _ = srv.Close() }()

	dials := 0
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			dials++
			return l.DialContext(ctx)
		},
	}}
	for i := 0; i < 3000; i++ {
		resp, err := client.Get("http://memconn/")
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d: %d %s", i, resp.StatusCode, body)
		}
	}
	if dials != 1 {
		t.Errorf("made %d connections, want 1 kept alive", dials)
	}
}

func TestDialAfterClose(t *testing.T) {
	l := Listen()
	_ = l.Close()
	if _, err := l.Dial(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Dial on a closed listener: %v", err)
	}
	if _, err := l.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Accept on a closed listener: %v", err)
	}
}

// The case an unbuffered pipe could deadlock: many HTTP/2 streams on one
// connection, each sending a large body while the server echoes it back, so
// both ends write at once and flow control frames cross.
func TestHTTP2FullDuplexStreams(t *testing.T) {
	l := Listen()
	var protos http.Protocols
	protos.SetUnencryptedHTTP2(true)
	srv := &http.Server{Protocols: &protos, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		_ = rc.EnableFullDuplex()
		buf := make([]byte, 16<<10)
		for {
			n, err := r.Body.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return
				}
				_ = rc.Flush()
			}
			if err != nil {
				return
			}
		}
	})}
	go func() { _ = srv.Serve(l) }()
	defer func() { _ = srv.Close() }()

	tr := &http.Transport{Protocols: &protos, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return l.DialContext(ctx)
	}}
	client := &http.Client{Transport: tr}

	const streams, size = 50, 1 << 20
	errs := make(chan error, streams)
	for i := 0; i < streams; i++ {
		go func() {
			pr, pw := io.Pipe()
			go func() {
				chunk := bytes.Repeat([]byte{byte(i)}, 32<<10)
				for sent := 0; sent < size; sent += len(chunk) {
					if _, err := pw.Write(chunk); err != nil {
						return
					}
				}
				_ = pw.Close()
			}()
			resp, err := client.Post("http://memconn/echo", "application/octet-stream", pr)
			if err != nil {
				errs <- err
				return
			}
			n, err := io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if err == nil && n != size {
				err = fmt.Errorf("echoed %d bytes, want %d", n, size)
			}
			errs <- err
		}()
	}
	deadline := time.After(60 * time.Second)
	for i := 0; i < streams; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatalf("deadlock: %d of %d streams still running after 60s", streams-i, streams)
		}
	}
}
