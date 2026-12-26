// Package socks implemented SOCKS protocol version 4, 4a and 5 (RFC1928).
//
// http://www.openssh.com/txt/socks4.protocol
//
// http://www.openssh.com/txt/socks4a.protocol
//
// http://www.rfc-editor.org/rfc/rfc1928.txt
package socks

import (
	"encoding/binary"

	ssaddr "github.com/shadowsocks/go-shadowsocks2/socks"
)

// ParseTarget returns the shared SOCKS5 and Shadowsocks wire address. A
// destination needs a non-empty host and a non-zero port, unlike a BIND reply.
func ParseTarget(address string) []byte {
	target := ssaddr.ParseAddr(address)
	if target == nil || (target[0] == AddressTypeDomain && target[1] == 0) || binary.BigEndian.Uint16(target[len(target)-2:]) == 0 {
		return nil
	}
	return target
}
