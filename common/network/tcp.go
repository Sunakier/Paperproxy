package network

import "net"

// SetTCPNoDelay explicitly requests low-latency TCP when enabled. Otherwise
// keep Go's TCP_NODELAY default (on) for both accepted and dialed sockets.
func SetTCPNoDelay(conn net.Conn, enabled bool) error {
	if !enabled {
		return nil
	}
	tcpConn, ok := conn.(*net.TCPConn)
	if !ok {
		return nil
	}
	return tcpConn.SetNoDelay(true)
}
