package protocol

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"sync"

	"github.com/layou233/zbproxy/v3/adapter"
	"github.com/layou233/zbproxy/v3/common"
	"github.com/layou233/zbproxy/v3/common/network"
	"github.com/layou233/zbproxy/v3/common/network/socks"
	"github.com/layou233/zbproxy/v3/common/proxyprotocol"
	"github.com/layou233/zbproxy/v3/config"
	"github.com/layou233/zbproxy/v3/protocol/minecraft"

	"github.com/phuslu/log"
)

func NewOutbound(logger *log.Logger, newConfig *config.Outbound) (adapter.Outbound, error) {
	if newConfig == nil {
		return nil, os.ErrInvalid
	}
	switch {
	case newConfig.Minecraft != nil:
		return minecraft.NewOutbound(logger, newConfig)
	}
	return &Plain{
		logger: logger,
		config: newConfig,
	}, nil
}

type Plain struct {
	access sync.RWMutex
	logger *log.Logger
	config *config.Outbound
	router adapter.Router
	dialer network.Dialer
}

var (
	_ adapter.Outbound         = (*Plain)(nil)
	_ adapter.MetadataOutbound = (*Plain)(nil)
	_ network.Dialer           = (*Plain)(nil)
)

func (o *Plain) Name() (name string) {
	o.access.RLock()
	if o.config != nil {
		name = o.config.Name
	}
	o.access.RUnlock()
	return
}

func (o *Plain) RelayBufferSize() int {
	o.access.RLock()
	defer o.access.RUnlock()
	if o.config == nil {
		return 0
	}
	return o.config.RelayBufferSize
}

func (o *Plain) PostInitialize(router adapter.Router, provider adapter.RouteResourceProvider) error {
	var err error
	if o.config.Dialer != "" {
		if o.config.SocketOptions != nil {
			return errors.New("socket options are not available when dialer is specified")
		}
		o.dialer, err = provider.FindOutboundByName(o.config.Dialer)
		if err != nil {
			return err
		}
	} else {
		o.dialer = network.NewSystemDialer(o.config.SocketOptions)
	}
	switch o.config.ProxyProtocolVersion {
	case proxyprotocol.VersionUnspecified,
		proxyprotocol.Version1,
		proxyprotocol.Version2:
	default:
		return fmt.Errorf("invalid proxy protocol version: %v", o.config.ProxyProtocolVersion)
	}
	switch o.config.ProxyOptions.Type {
	case "socks", "socks5", "socks4a", "socks4":
		o.dialer = &socks.Client{
			Dialer:  o.dialer,
			Version: o.config.ProxyOptions.Type,
			Network: o.config.ProxyOptions.Network,
			Address: o.config.ProxyOptions.Address,
		}
	}
	o.router = router
	return nil
}

func (o *Plain) Reload(options adapter.OutboundReloadOptions) error {
	o.access.Lock()
	defer o.access.Unlock()
	o.config = options.Config
	return o.PostInitialize(o.router, &options)
}

func (o *Plain) DialContext(ctx context.Context, networkName string, address string) (net.Conn, error) {
	o.access.RLock()
	defer o.access.RUnlock()
	conn, err := o.dialer.DialContext(ctx, networkName, address)
	if err != nil {
		return nil, err
	}
	if o.config.SocketOptions != nil {
		if err = network.SetTCPNoDelay(conn, o.config.SocketOptions.TCPNoDelay); err != nil {
			conn.Close()
			return nil, err
		}
	}
	return conn, nil
}

func (o *Plain) DialContextWithMetadata(ctx context.Context, networkName string, address string, metadata *adapter.Metadata) (net.Conn, error) {
	o.access.RLock()
	defer o.access.RUnlock()
	conn, err := adapter.DialContextWithMetadata(o.dialer, ctx, networkName, address, metadata)
	if err != nil {
		return nil, err
	}
	if o.config.SocketOptions != nil {
		if err = network.SetTCPNoDelay(conn, o.config.SocketOptions.TCPNoDelay); err != nil {
			conn.Close()
			return nil, err
		}
	}
	if o.config.ProxyProtocolVersion != proxyprotocol.VersionUnspecified {
		var localAddress netip.AddrPort
		localAddress, err = netip.ParseAddrPort(conn.LocalAddr().String())
		if err != nil {
			conn.Close()
			return nil, common.Cause("failed to parse local address: ", err)
		}
		err = (&proxyprotocol.Header{
			Version:           uint8(o.config.ProxyProtocolVersion),
			Command:           proxyprotocol.CommandProxy,
			TransportProtocol: proxyprotocol.TransportProtocolByNetwork(networkName) | proxyprotocol.AddressFamilyByAddr(metadata.SourceAddress.Addr()),
			SourceAddress:     metadata.SourceAddress,
		}).WriteHeader(conn, localAddress)
		if err != nil {
			conn.Close()
			return nil, common.Cause("failed to write PROXY protocol header: ", err)
		}
	}
	return conn, nil
}
