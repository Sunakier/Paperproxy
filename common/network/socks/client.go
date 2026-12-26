package socks

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"

	"github.com/layou233/zbproxy/v3/common/network/internal/dial"
)

type Client struct {
	Dialer             dial.Dialer
	Version            string
	Network            string
	Address            string
	Username, Password string
	Methods            []byte
}

// NewClientFromURL
//
// socks(5)://username:password@127.0.0.1:1080
//
// socks4(a)://userid@127.0.0.1:1080
func NewClientFromURL(dialer dial.Dialer, s string) (*Client, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	c := &Client{Dialer: dialer}
	switch u.Scheme {
	case "socks", "socks5", "":
		c.Version = "5"
		c.Username = u.User.Username()
		c.Password, _ = u.User.Password()
	case "socks4a":
		c.Version = "4a"
		c.Username = u.User.Username()
	case "socks4":
		c.Version = "4"
		c.Username = u.User.Username()
	default:
		return nil, fmt.Errorf("socks: unknown SOCKS version: %v", u.Scheme)
	}
	c.Network = "tcp" // TODO: tcp4, tcp6 and unix support
	c.Address = u.Host
	return c, nil
}

func (c *Client) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	switch network {
	case "tcp", "tcp4", "tcp6":
	default:
		return nil, net.UnknownNetworkError(network)
	}
	proxyNetwork := c.Network
	if proxyNetwork == "" {
		proxyNetwork = "tcp"
	}
	return dial.Proxy(ctx, c.Dialer, proxyNetwork, c.Address, func(ctx context.Context, conn net.Conn) (net.Conn, error) {
		return conn, c.handshake(ctx, conn, conn, network, address)
	})
}

func (c *Client) Handshake(r io.Reader, w io.Writer, network, address string) error {
	return c.handshake(context.Background(), r, w, network, address)
}

func (c *Client) handshake(ctx context.Context, r io.Reader, w io.Writer, network, address string) error {
	switch c.GetVersion() {
	case "5":
		return c.handshake5(r, w, network, address)
	case "4a":
		return c.handshake4A(r, w, address)
	case "4":
		return c.handshake4(ctx, r, w, address)
	}
	return fmt.Errorf("socks: unknown SOCKS version: %v", c.Version)
}

func (c *Client) GetVersion() string {
	switch version := strings.ToLower(c.Version); version {
	case "5", "4a", "4":
		return version
	case "", "socks", "socks5":
		return "5"
	case "socks4a":
		return "4a"
	case "socks4":
		return "4"
	}
	return "UNKNOWN"
}
