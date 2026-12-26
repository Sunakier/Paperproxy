package network

import (
	"context"
	"net"
	"strconv"
	"syscall"

	"github.com/layou233/zbproxy/v3/common/network/internal/dial"
)

var SystemDialer = &systemOutbound{Dialer: net.Dialer{Timeout: dial.Timeout}}

func NewSystemDialer(options *OutboundSocketOptions) Dialer {
	if options == nil {
		return SystemDialer
	}

	out := &systemOutbound{
		Dialer: net.Dialer{
			Control: NewDialerControlFromOptions(options),
			Timeout: dial.Timeout,
		},
	}
	SetDialerTCPKeepAlive(&out.Dialer, options.KeepAliveConfig())
	if options.SendThrough != "" {
		out.Dialer.LocalAddr = &net.TCPAddr{IP: net.ParseIP(options.SendThrough)}
	}
	if options.MultiPathTCP {
		SetDialerMultiPathTCP(&out.Dialer, true)
	}
	out.TCPNoDelay = options.TCPNoDelay

	return out
}

type ControlFunc = func(network string, address string, c syscall.RawConn) error

type systemOutbound struct {
	net.Dialer
	TCPNoDelay bool
}

func (o *systemOutbound) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := o.Dialer.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	if err = SetTCPNoDelay(conn, o.TCPNoDelay); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func (o *systemOutbound) DialTCPContext(ctx context.Context, network, address string) (*net.TCPConn, error) {
	conn, err := o.DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	return conn.(*net.TCPConn), nil
}

func (o *systemOutbound) DialContextWithSRV(ctx context.Context, network string, address string, serviceName string) (net.Conn, error) {
	var proto string
	switch network {
	case "tcp", "tcp4", "tcp6":
		proto = "tcp"
	case "udp", "udp4", "udp6":
		proto = "udp"
	default:
		return nil, net.UnknownNetworkError(network)
	}
	ctx, cancel := context.WithTimeout(ctx, dial.Timeout)
	defer cancel()
	domain, _, err := net.SplitHostPort(address)
	if err != nil {
		domain = address
	}
	if net.ParseIP(domain) != nil {
		return o.DialContext(ctx, network, address)
	}
	_, srvResults, _ := net.DefaultResolver.LookupSRV(ctx, serviceName, proto, domain)
	for _, result := range srvResults {
		conn, err := o.DialContext(ctx, network, net.JoinHostPort(result.Target, strconv.Itoa(int(result.Port))))
		if err == nil {
			return conn, nil
		}
	}
	return o.DialContext(ctx, network, address)
}
