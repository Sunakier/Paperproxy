package network

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/layou233/zbproxy/v3/common/network/internal/dial"
	"github.com/layou233/zbproxy/v3/common/network/socks"
	"github.com/shadowsocks/go-shadowsocks2/core"
)

type ProxyOptions struct {
	Type     string `json:",omitempty"`
	Network  string `json:",omitempty"`
	Address  string `json:",omitempty"`
	Username string `json:",omitempty"`
	Password string `json:",omitempty"`
	Method   string `json:",omitempty"`
}

func ValidateProxyOptions(options ProxyOptions) error {
	switch options.Network {
	case "", "tcp", "tcp4", "tcp6":
	default:
		return errors.New("proxy network must be tcp, tcp4 or tcp6")
	}
	switch strings.ToLower(options.Type) {
	case "", "direct":
		if options.Address != "" || options.Username != "" || options.Password != "" || options.Method != "" {
			return errors.New("direct connections do not accept proxy parameters")
		}
		return nil
	case "socks", "socks5":
		if options.Method != "" || (options.Username == "") != (options.Password == "") || len(options.Username) > 255 || len(options.Password) > 255 {
			return errors.New("SOCKS5 accepts either no credentials or a username and password of 1-255 bytes each")
		}
	case "socks4", "socks4a":
		if options.Method != "" || options.Password != "" || strings.ContainsRune(options.Username, 0) {
			return errors.New("SOCKS4 only accepts a username without NUL bytes")
		}
	case "ss", "shadowsocks":
		if options.Username != "" || options.Password == "" {
			return errors.New("Shadowsocks requires a password and no username")
		}
		switch strings.ToLower(options.Method) {
		case "aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305":
		default:
			return errors.New("Shadowsocks method must be aes-128-gcm, aes-256-gcm or chacha20-ietf-poly1305")
		}
	default:
		return errors.New("unsupported proxy type")
	}
	host, port, err := net.SplitHostPort(options.Address)
	if err != nil || host == "" || len(host) > 253 || strings.ContainsAny(host, "/@?#\x00 \r\n\t") {
		return errors.New("proxy address must be host:port or [IPv6]:port")
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
		return errors.New("proxy port must be between 1 and 65535")
	}
	return nil
}

// NewProxyDialer wraps the configured transport so routes, socket options and
// health checks use the same next hop. A failed tunnel never falls back to TCP.
func NewProxyDialer(base Dialer, options ProxyOptions) (Dialer, error) {
	if err := ValidateProxyOptions(options); err != nil {
		return nil, err
	}
	if base == nil {
		return nil, errors.New("missing base dialer")
	}
	if options.Network == "" {
		options.Network = "tcp"
	}
	switch strings.ToLower(options.Type) {
	case "", "direct":
		return base, nil
	case "ss", "shadowsocks":
		cipher, err := core.PickCipher(options.Method, nil, options.Password)
		if err != nil {
			return nil, fmt.Errorf("initialize Shadowsocks: %w", err)
		}
		return &shadowsocksDialer{base, options.Network, options.Address, cipher}, nil
	default:
		return &socks.Client{
			Dialer: base, Version: options.Type, Network: options.Network, Address: options.Address,
			Username: options.Username, Password: options.Password,
		}, nil
	}
}

type shadowsocksDialer struct {
	base             Dialer
	network, address string
	cipher           core.StreamConnCipher
}

func (s *shadowsocksDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, net.UnknownNetworkError(network)
	}
	target := socks.ParseTarget(address)
	if target == nil {
		return nil, errors.New("Shadowsocks: invalid destination")
	}
	return dial.Proxy(ctx, s.base, s.network, s.address, func(_ context.Context, conn net.Conn) (net.Conn, error) {
		tunnel := s.cipher.StreamConn(conn)
		// Shadowsocks has no CONNECT acknowledgement. Only an application
		// response can confirm that the remote destination is available.
		if _, err := tunnel.Write(target); err != nil {
			return nil, fmt.Errorf("Shadowsocks: write destination: %w", err)
		}
		return tunnel, nil
	})
}
