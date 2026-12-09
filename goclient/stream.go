package goclient

import (
	pb "github.com/projectqai/proto/go"
)

// StreamReaders lists the actors reading a component of an entity through
// stream sessions, as the engine says in the entity's StreamComponent. A
// producer uses it to decide what to produce.
func StreamReaders(sc *pb.StreamComponent, component pb.EntityComponent) []string {
	for _, s := range sc.GetStreams() {
		if s.GetComponent() == component {
			return s.GetReaders()
		}
	}
	return nil
}

// CameraStreamEntity is the entity a camera's source s is written to: the
// camera itself for its main stream, `<cam>.<role>` for another role
// (`<cam>.sub`, `<cam>.snapshot`), a child with DeviceComponent.parent =
// cam.
func CameraStreamEntity(cam string, s *pb.MediaStream) string {
	switch s.GetRole() {
	case pb.MediaStreamRole_MediaStreamRoleSub:
		return cam + ".sub"
	case pb.MediaStreamRole_MediaStreamRoleSnapshot:
		return cam + ".snapshot"
	}
	return cam
}
