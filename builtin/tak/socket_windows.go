//go:build windows

package view

import (
	"context"
	"net"
	"strconv"
	"syscall"
)

// listenShared binds a UDP port that another TAK client on this machine may
// hold too, as it does the mesh ports.
func listenShared(ctx context.Context, port int) (net.PacketConn, error) {
	lc := net.ListenConfig{
		Control: func(network, address string, c syscall.RawConn) error {
			var serr error
			err := c.Control(func(fd uintptr) {
				serr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
			})
			if err != nil {
				return err
			}
			return serr
		},
	}
	return lc.ListenPacket(ctx, "udp4", ":"+strconv.Itoa(port))
}
