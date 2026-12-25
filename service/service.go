package service

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"

	"github.com/layou233/zbproxy/v3/adapter"
	"github.com/layou233/zbproxy/v3/common"
	"github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/bufio"
	"github.com/layou233/zbproxy/v3/common/network"
	"github.com/layou233/zbproxy/v3/common/proxyprotocol"
	"github.com/layou233/zbproxy/v3/common/set"
	"github.com/layou233/zbproxy/v3/common/stats"
	"github.com/layou233/zbproxy/v3/config"
	"github.com/layou233/zbproxy/v3/protocol/minecraft"

	"github.com/phuslu/log"
)

type Service struct {
	tcpListener     *net.TCPListener
	ctx             context.Context
	router          adapter.Router
	logger          *log.Logger
	config          *config.Service
	legacyOutbound  adapter.Outbound
	listenAddress   string
	ipAccessLists   []access.IPListMatcher
	connectionSlots chan struct{}
	statistics      *stats.Collector
	policyMu        sync.RWMutex
	ipPolicy        *access.IPPolicyMatcher

	// TODO: udp service
}

var _ adapter.Service = (*Service)(nil)

func NewService(logger *log.Logger, newConfig *config.Service, statistics *stats.Collector) *Service {
	return &Service{
		listenAddress: ":" + strconv.Itoa(int(newConfig.Listen)),
		logger:        logger,
		config:        newConfig,
		statistics:    statistics,
	}
}

func (s *Service) listenLoop() {
	for {
		conn, err := s.tcpListener.AcceptTCP()
		if err != nil {
			return
		}
		acceptedConn := conn
		slots := s.connectionSlots
		serviceConfig := s.config
		serviceContext := s.ctx
		legacyOutbound := s.legacyOutbound
		router := s.router
		ipAccessLists := s.ipAccessLists
		s.policyMu.RLock()
		dynamicPolicy := s.ipPolicy
		s.policyMu.RUnlock()
		if err = network.SetTCPNoDelay(acceptedConn, serviceConfig.SocketOptions != nil && serviceConfig.SocketOptions.TCPNoDelay); err != nil {
			acceptedConn.Close()
			s.logger.Warn().Str("service", serviceConfig.Name).Err(err).Msg("Failed to configure TCP connection")
			continue
		}
		if slots != nil {
			select {
			case slots <- struct{}{}:
			case <-serviceContext.Done():
				acceptedConn.Close()
				return
			default:
				acceptedConn.SetLinger(0)
				acceptedConn.Close()
				s.logger.Warn().Str("service", serviceConfig.Name).Msg("Rejected connection because MaxConnections was reached")
				continue
			}
		}
		go func() {
			if slots != nil {
				defer func() { <-slots }()
			}
			var netConn net.Conn = acceptedConn
			tcpAddress := acceptedConn.RemoteAddr().(*net.TCPAddr)
			ipString := tcpAddress.IP.String()
			if (ipAccessLists != nil && !access.CheckIP(ipAccessLists, serviceConfig.IPAccess.Mode, ipString, serviceConfig.IPAccess.Match)) ||
				(dynamicPolicy != nil && !dynamicPolicy.Allow(ipString)) {
				acceptedConn.SetLinger(0)
				acceptedConn.Close()
				s.logger.Warn().Str("service", serviceConfig.Name).Str("ip", ipString).Msg("Rejected by access control")
				return
			}
			metadata := &adapter.Metadata{
				ServiceName:         serviceConfig.Name,
				DestinationHostname: serviceConfig.TargetAddress,
				DestinationPort:     serviceConfig.TargetPort,
				RelayBufferSize:     serviceConfig.RelayBufferSize,
				SourceAddress:       netip.AddrPortFrom(common.MustOK(netip.AddrFromSlice(tcpAddress.IP)).Unmap(), uint16(tcpAddress.Port)),
			}
			metadata.GenerateID()
			if s.statistics != nil {
				tracker := s.statistics.Begin(stats.ConnectionInfo{
					ID:         metadata.ConnectionID,
					Service:    serviceConfig.Name,
					RemoteAddr: ipString,
				})
				metadata.Stats = tracker
				defer s.statistics.End(tracker)
			}
			var bufConn *bufio.CachedConn
			if serviceConfig.EnableProxyProtocol {
				bufConn = bufio.NewCachedConn(acceptedConn)
				netConn = bufConn
				changed, err := proxyprotocol.HandleConnection(bufConn, metadata)
				if err != nil {
					bufConn.Close()
					s.logger.Warn().Str("id", metadata.ConnectionID).Str("service", serviceConfig.Name).
						Str("ip", ipString).Err(err).Msg("Error when reading PROXY protocol header")
					return
				}
				if changed {
					ipString = metadata.SourceAddress.Addr().String()
					if metadata.Stats != nil {
						metadata.Stats.SetRemoteAddr(ipString)
					}
				}
			}
			s.logger.Info().Str("id", metadata.ConnectionID).Str("service", serviceConfig.Name).
				Str("ip", ipString).Msg("New inbound connection")
			if legacyOutbound != nil {
				defer s.logger.Info().Str("id", metadata.ConnectionID).Str("service", serviceConfig.Name).
					Str("ip", ipString).Msg("Disconnected")
				defer netConn.Close()
				switch outbound := legacyOutbound.(type) {
				case *minecraft.Outbound:
					bufConn = bufio.NewCachedConn(netConn)
					err = minecraft.SniffClientHandshake(bufConn, metadata)
					bufConn.Release()
					if err != nil {
						s.logger.Warn().Str("id", metadata.ConnectionID).Str("service", serviceConfig.Name).
							Str("ip", ipString).Err(err).Msg("Error when reading Minecraft handshake")
						return
					}
					metadata.UpdateStatsIdentity()
					err = outbound.InjectConnection(serviceContext, bufConn, metadata)
					if err != nil {
						s.logger.Info().Str("id", metadata.ConnectionID).Str("service", serviceConfig.Name).
							Str("player", metadata.Minecraft.PlayerName).Err(err).Msg("Handling Minecraft connection")
					}
				}
			} else {
				router.HandleConnection(netConn, metadata)
			}
		}()
	}
}

func (s *Service) Start(ctx context.Context) error {
	var err error
	// handle legacy modes
	if s.config.Minecraft != nil && s.config.TLSSniffing != nil {
		return errors.New("Minecraft and TLSSniffing are mutually exclusive in legacy mode")
	}
	if s.config.Minecraft != nil {
		s.legacyOutbound, err = minecraft.NewOutbound(s.logger, &config.Outbound{
			Name:            "legacy-" + s.config.Name,
			TargetAddress:   s.config.TargetAddress,
			TargetPort:      s.config.TargetPort,
			RelayBufferSize: s.config.RelayBufferSize,
			Minecraft:       s.config.Minecraft,
			SocketOptions:   network.ConvertLegacyOutboundOptions(s.config.SocketOptions),
		})
		if err != nil {
			return common.Cause("initialize legacy Minecraft outbound: ", err)
		}
		err = s.legacyOutbound.PostInitialize(s.router, s.router)
		if err != nil {
			return common.Cause("post initialize legacy Minecraft outbound: ", err)
		}
	}

	// load legacy IP access control
	if s.config.IPAccess.Mode != access.DefaultMode {
		var rawLists []set.StringSet
		rawLists, err = s.router.FindListsByTag(s.config.IPAccess.ListTags)
		if err != nil {
			return common.Cause("load access control lists: ", err)
		}
		s.ipAccessLists, err = access.BuildIPListMatchers(rawLists)
		if err != nil {
			return common.Cause("parse IP access control lists: ", err)
		}
	}

	listenConfig := &net.ListenConfig{
		Control: network.NewListenerControlFromOptions(s.config.SocketOptions),
	}
	if s.config.SocketOptions != nil {
		network.SetListenerTCPKeepAlive(listenConfig, s.config.SocketOptions.KeepAliveConfig())
		if s.config.SocketOptions.MultiPathTCP {
			network.SetListenerMultiPathTCP(listenConfig, true)
		}
	}
	listener, err := listenConfig.Listen(ctx, "tcp", s.listenAddress)
	if err != nil {
		return common.Cause("start listening: ", err)
	}
	s.tcpListener = listener.(*net.TCPListener)
	s.ctx = ctx
	if s.config.MaxConnections > 0 {
		s.connectionSlots = make(chan struct{}, s.config.MaxConnections)
	} else {
		s.connectionSlots = nil
	}
	s.logger.Info().Str("service", s.config.Name).Msg("Listening on " + s.listenAddress)

	go s.listenLoop()
	return nil
}

func (s *Service) Reload(ctx context.Context, newConfig *config.Service) error {
	if s.tcpListener == nil {
		return os.ErrClosed
	}
	s.closeListener()
	s.listenAddress = ":" + strconv.Itoa(int(newConfig.Listen))
	s.config = newConfig
	s.legacyOutbound = nil
	s.ipAccessLists = nil
	s.connectionSlots = nil
	return s.Start(ctx)
}

func (s *Service) UpdateRouter(router adapter.Router) {
	s.router = router
}

func (s *Service) SetIPPolicy(policy access.IPPolicy) error {
	matcher, err := access.NewIPPolicyMatcher(policy)
	if err != nil {
		return err
	}
	s.policyMu.Lock()
	old := s.ipPolicy
	s.ipPolicy = matcher
	s.policyMu.Unlock()
	if old != nil {
		_ = old.Close()
	}
	return nil
}

func (s *Service) Close() error {
	err := s.closeListener()
	s.policyMu.Lock()
	policy := s.ipPolicy
	s.ipPolicy = nil
	s.policyMu.Unlock()
	if policy != nil {
		_ = policy.Close()
	}
	return err
}

func (s *Service) closeListener() error {
	if s.tcpListener == nil {
		return os.ErrClosed
	}
	err := s.tcpListener.Close()
	s.tcpListener = nil
	return err
}
