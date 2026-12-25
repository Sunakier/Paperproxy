package network

import "net"

// SetTCPNoDelay applies the low-latency TCP setting when conn is a TCP
// connection. Non-TCP transports are intentionally left untouched.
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
