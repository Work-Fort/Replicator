//go:build windows

package printer

import (
	"context"
	"net"
	"syscall"
)

// listenBroadcastUDP opens a UDP socket with SO_BROADCAST set.
func listenBroadcastUDP(ctx context.Context) (net.PacketConn, error) {
	lc := net.ListenConfig{Control: func(_, _ string, c syscall.RawConn) error {
		var serr error
		err := c.Control(func(fd uintptr) {
			serr = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_BROADCAST, 1)
		})
		if err != nil {
			return err
		}
		return serr
	}}
	return lc.ListenPacket(ctx, "udp4", ":0")
}
