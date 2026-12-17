//go:build !windows

package sdnotify

import (
	"fmt"
	"net"
)

// send writes state as one datagram to the unix socket addr. On Linux the
// net package maps a leading "@" to the abstract namespace.
func send(addr, state string) error {
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: addr, Net: "unixgram"})
	if err != nil {
		return fmt.Errorf("sdnotify: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte(state)); err != nil {
		return fmt.Errorf("sdnotify: %w", err)
	}
	return nil
}
