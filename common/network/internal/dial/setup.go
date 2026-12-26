// Package dial shares the connection setup budget across TCP and proxy hops.
package dial

import (
	"context"
	"net"
	"time"
)

const Timeout = 10 * time.Second

type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// Proxy bounds both dialing the next hop and negotiating the tunnel. A shorter
// caller deadline takes precedence. A successful relay outlives the dial context.
func Proxy(ctx context.Context, base Dialer, network, address string, handshake func(context.Context, net.Conn) (net.Conn, error)) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	conn, err := base.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	tunnel, err := handshake(ctx, conn)
	if !stop() {
		return nil, ctx.Err()
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err == nil {
		err = conn.SetDeadline(time.Time{})
	}
	if err != nil {
		conn.Close()
		return nil, err
	}
	return tunnel, nil
}
