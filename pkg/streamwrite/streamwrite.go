// Package streamwrite writes values of entities' components through a
// StreamService session (Open) instead of a Write call per value: the
// engine checks a session's scopes once, when it opens, and every value
// after that goes down the same stream.
//
// A Writer opens its session on the first write, with the scopes of what
// it writes, and opens it again when a value names a scope the session does
// not have or the session ended (an error the engine ends it with is
// returned by the write that caused it; the next write opens anew).
package streamwrite

import (
	"context"
	"slices"
	"sync"

	pb "github.com/projectqai/proto/go"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// Writer writes values through a session. Its methods may be called from
// several goroutines; writes go one at a time, in order.
type Writer struct {
	client pb.StreamServiceClient

	mu     sync.Mutex
	scopes []*pb.StreamScope
	sess   *session
}

type session struct {
	cancel context.CancelFunc
	stream pb.StreamService_OpenClient
}

// New makes a writer of client. Nothing is opened until the first write.
func New(client pb.StreamServiceClient) *Writer {
	return &Writer{client: client}
}

// Write writes values and returns the fresh the engine gave each, in order.
// The session it opens lives as long as the ctx it was opened with, or
// until Close: a writer is meant for one producer's loop and its context.
func (w *Writer) Write(ctx context.Context, values ...*pb.Entity) ([]*timestamppb.Timestamp, error) {
	if len(values) == 0 {
		return nil, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if added := w.addScopes(values); added && w.sess != nil {
		w.closeLocked() // reopened with the scopes added
	}
	if w.sess == nil {
		if err := w.openLocked(ctx); err != nil {
			return nil, err
		}
	}
	fresh, err := w.writeLocked(values)
	if err != nil {
		w.closeLocked()
		return nil, err
	}
	return fresh, nil
}

// Close ends the session, if one is open.
func (w *Writer) Close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closeLocked()
}

func (w *Writer) openLocked(ctx context.Context) error {
	sctx, cancel := context.WithCancel(ctx)
	stream, err := w.client.Open(sctx)
	if err != nil {
		cancel()
		return err
	}
	if err := stream.Send(&pb.StreamRequest{Msg: &pb.StreamRequest_Open{Open: &pb.OpenStream{Write: w.scopes}}}); err != nil {
		cancel()
		return recvErr(stream, err)
	}
	for {
		resp, err := stream.Recv()
		if err != nil {
			cancel()
			return err
		}
		if resp.GetOpened() != nil {
			break
		}
	}
	w.sess = &session{cancel: cancel, stream: stream}
	return nil
}

func (w *Writer) writeLocked(values []*pb.Entity) ([]*timestamppb.Timestamp, error) {
	s := w.sess
	if err := s.stream.Send(&pb.StreamRequest{Msg: &pb.StreamRequest_Write{Write: &pb.StreamWriteRequest{Values: values}}}); err != nil {
		return nil, recvErr(s.stream, err)
	}
	for {
		resp, err := s.stream.Recv()
		if err != nil {
			return nil, err
		}
		if ack := resp.GetAck(); ack != nil {
			return ack.GetFresh(), nil
		}
		// a heartbeat: nothing is read through this session
	}
}

func (w *Writer) closeLocked() {
	if w.sess == nil {
		return
	}
	_ = w.sess.stream.CloseSend()
	w.sess.cancel()
	w.sess = nil
}

// recvErr is why a send failed: gRPC reports the status a stream ended
// with on Recv, a failed Send says only that it ended.
func recvErr(stream pb.StreamService_OpenClient, sendErr error) error {
	if _, err := stream.Recv(); err != nil {
		return err
	}
	return sendErr
}

// what a value carries that is no scope of its own (as the engine's
// valueKeys): its id, and Lifetime and Controller, which travel with it
var notScoped = map[protoreflect.Name]bool{"id": true, "lifetime": true, "controller": true}

// addScopes adds the scopes the values write that the writer has not, and
// says whether there were any.
func (w *Writer) addScopes(values []*pb.Entity) bool {
	added := false
	for _, e := range values {
		e.ProtoReflect().Range(func(fd protoreflect.FieldDescriptor, _ protoreflect.Value) bool {
			if notScoped[fd.Name()] {
				return true
			}
			c := pb.EntityComponent(fd.Number())
			if !slices.ContainsFunc(w.scopes, func(s *pb.StreamScope) bool {
				return s.GetEntityId() == e.GetId() && s.GetComponent() == c
			}) {
				w.scopes = append(w.scopes, &pb.StreamScope{EntityId: e.GetId(), Component: c})
				added = true
			}
			return true
		})
	}
	return added
}
