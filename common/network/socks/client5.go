package socks

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	ssaddr "github.com/shadowsocks/go-shadowsocks2/socks"
)

const (
	version5 byte = 5

	AuthTypeNotRequired       byte = 0x00
	AuthTypeGSSAPI            byte = 0x01
	AuthTypeUsernamePassword  byte = 0x02
	AuthTypeNoAcceptedMethods byte = 0xFF

	UsernamePasswordStatusSuccess byte = 0x00
	UsernamePasswordStatusFailure byte = 0x01

	CommandConnect      byte = 0x01
	CommandBind         byte = 0x02
	CommandUDPAssociate byte = 0x03

	AddressTypeIPv4   byte = 0x01
	AddressTypeDomain byte = 0x03
	AddressTypeIPv6   byte = 0x04

	ReplyCode5Success                byte = 0
	ReplyCode5Failure                byte = 1
	ReplyCode5NotAllowed             byte = 2
	ReplyCode5NetworkUnreachable     byte = 3
	ReplyCode5HostUnreachable        byte = 4
	ReplyCode5ConnectionRefused      byte = 5
	ReplyCode5TTLExpired             byte = 6
	ReplyCode5Unsupported            byte = 7
	ReplyCode5AddressTypeUnsupported byte = 8
)

func (c *Client) handshake5(r io.Reader, w io.Writer, network, address string) error {
	target := ParseTarget(address)
	if target == nil {
		return errors.New("socks: invalid destination")
	}

	methods := c.Methods
	if c.Username != "" || c.Password != "" {
		if len(c.Username) == 0 || len(c.Username) > 255 || len(c.Password) == 0 || len(c.Password) > 255 {
			return errors.New("socks: username and password require 1 to 255 bytes each")
		}
		// An explicitly authenticated connection must not negotiate no-auth.
		methods = []byte{AuthTypeUsernamePassword}
	} else if len(methods) == 0 {
		methods = []byte{AuthTypeNotRequired}
	}
	if len(methods) > 255 {
		return errors.New("socks: too many authentication methods")
	}
	if _, err := w.Write(append([]byte{version5, byte(len(methods))}, methods...)); err != nil {
		return err
	}
	var response [2]byte
	if _, err := io.ReadFull(r, response[:]); err != nil {
		return err
	}
	if response[0] != version5 || !bytes.Contains(methods, response[1:]) {
		return errors.New("socks: server refused the offered authentication methods")
	}
	switch response[1] {
	case AuthTypeNotRequired:
	case AuthTypeUsernamePassword:
		if c.Username == "" || c.Password == "" {
			return errors.New("socks: credentials are missing")
		}
		// RFC 1929. Do not include the request or credentials in errors.
		auth := append([]byte{1, byte(len(c.Username))}, c.Username...)
		auth = append(auth, byte(len(c.Password)))
		auth = append(auth, c.Password...)
		if _, err := w.Write(auth); err != nil {
			return err
		}
		if _, err := io.ReadFull(r, response[:]); err != nil {
			return err
		}
		if response[0] != 1 || response[1] != UsernamePasswordStatusSuccess {
			return errors.New("socks: username/password authentication failed")
		}
	default:
		return errors.New("socks: unsupported authentication method")
	}

	if _, err := w.Write(append([]byte{version5, CommandConnect, 0}, target...)); err != nil {
		return err
	}
	var reply [3]byte
	if _, err := io.ReadFull(r, reply[:]); err != nil {
		return err
	}
	if reply[0] != version5 || reply[2] != 0 {
		return errors.New("socks: invalid CONNECT response")
	}
	if reply[1] != ReplyCode5Success {
		return fmt.Errorf("socks: CONNECT failed with reply code %d", reply[1])
	}
	_, err := ssaddr.ReadAddr(r)
	return err
}
