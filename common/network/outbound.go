// Package network contains all protocols for remote connection used by ZBProxy.
//
// To implement an outbound protocol, one needs to do the following:
// 1. Implement the interface(s) below.
package network

import (
	"io"

	"github.com/layou233/zbproxy/v3/common/network/internal/dial"
)

type Dialer = dial.Dialer

type Handshake interface {
	Handshake(r io.Reader, w io.Writer, network, address string) error
}
