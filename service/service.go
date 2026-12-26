package service

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"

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

// Service owns a candidate or a published configuration. The instance
// serializes Prepare/Activate/Abort across the services in one revision.
type Service struct {
	mu      sync.Mutex
	state   *serviceState
	binding *binding
	active  bool
}

// serviceState is immutable after publication. A connection retains its
// original routing and outbound configuration until the relay exits.
type serviceState struct {
	ctx            context.Context
	router         adapter.Router
	logger         *log.Logger
	config         *config.Service
	legacyOutbound *minecraft.Outbound
	ipAccessLists  []access.IPListMatcher
	statistics     *stats.Collector
	ipPolicy       *access.PolicyStore
	ownsPolicy     bool
}

// One listening socket, accept loop and connection count survive revisions.
type binding struct {
	socket      *net.TCPListener
	mu          sync.RWMutex
	current     *serviceState
	connections atomic.Int64
}

var _ adapter.Service = (*Service)(nil)

func NewService(logger *log.Logger, newConfig *config.Service, statistics *stats.Collector) *Service {
	return NewServiceWithPolicyStore(logger, newConfig, statistics, nil)
}

// NewServiceWithPolicyStore borrows the instance's dynamic policy. Standalone
// services with no shared store retain ownership of their own policy.
func NewServiceWithPolicyStore(logger *log.Logger, newConfig *config.Service, statistics *stats.Collector, store *access.PolicyStore) *Service {
	owned := store == nil
	if owned {
		store = &access.PolicyStore{}
	}
	return &Service{state: &serviceState{
		logger:     logger,
		config:     newConfig,
		statistics: statistics,
		ipPolicy:   store,
		ownsPolicy: owned,
	}}
}

func (b *binding) listenLoop() {
	for {
		conn, err := b.socket.AcceptTCP()
		if err != nil {
			return
		}
		// Both dynamic and static IP filters evaluate the TCP peer. Do not
		// treat an unverified PROXY header as an authenticated client address.
		b.mu.RLock()
		state := b.current
		if state == nil {
			b.mu.RUnlock()
			conn.Close()
			return
		}
		cfg := state.config
		ip := conn.RemoteAddr().(*net.TCPAddr).IP.String()
		full := cfg.MaxConnections > 0 && b.connections.Load() >= int64(cfg.MaxConnections)
		allowed := !full && state.ipPolicy.Allow(ip)
		b.mu.RUnlock()
		if !allowed {
			conn.SetLinger(0)
			conn.Close()
			if full {
				state.logger.Warn().Str("service", cfg.Name).Msg("Rejected connection because MaxConnections was reached")
			} else {
				state.logger.Warn().Str("service", cfg.Name).Str("ip", ip).Msg("Rejected by access control")
			}
			continue
		}
		// Count even when unlimited, so a later limit includes existing relays.
		b.connections.Add(1)
		go func() {
			defer b.connections.Add(-1)
			state.handleConnection(conn, ip)
		}()
	}
}

func (s *serviceState) handleConnection(acceptedConn *net.TCPConn, ipString string) {
	serviceConfig := s.config
	if s.ipAccessLists != nil && !access.CheckIP(s.ipAccessLists, serviceConfig.IPAccess.Mode, ipString, serviceConfig.IPAccess.Match) {
		acceptedConn.SetLinger(0)
		acceptedConn.Close()
		s.logger.Warn().Str("service", serviceConfig.Name).Str("ip", ipString).Msg("Rejected by access control")
		return
	}
	if err := network.SetTCPNoDelay(acceptedConn, serviceConfig.SocketOptions != nil && serviceConfig.SocketOptions.TCPNoDelay); err != nil {
		acceptedConn.Close()
		s.logger.Warn().Str("service", serviceConfig.Name).Err(err).Msg("Failed to configure TCP connection")
		return
	}
	var netConn net.Conn = acceptedConn
	tcpAddress := acceptedConn.RemoteAddr().(*net.TCPAddr)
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
	if s.legacyOutbound == nil {
		s.router.HandleConnection(netConn, metadata)
		return
	}
	bufConn = bufio.NewCachedConn(netConn)
	defer bufConn.Close()
	if err := minecraft.SniffClientHandshake(bufConn, metadata); err != nil {
		s.logger.Warn().Str("id", metadata.ConnectionID).Str("service", serviceConfig.Name).
			Str("ip", ipString).Err(err).Msg("Error when reading Minecraft handshake")
		return
	}
	// InjectConnection rewinds the sniffed login data. Keep the cache alive.
	metadata.UpdateStatsIdentity()
	if err := s.legacyOutbound.InjectConnection(s.ctx, bufConn, metadata); err != nil {
		s.logger.Info().Str("id", metadata.ConnectionID).Str("service", serviceConfig.Name).
			Str("player", metadata.Minecraft.PlayerName).Err(err).Msg("Handling Minecraft connection")
	}
}

func (s *Service) Start(ctx context.Context) error {
	if err := s.Prepare(ctx, nil); err != nil {
		s.Abort()
		return err
	}
	s.Activate()
	return nil
}

// Called under s.mu. An older service handle can outlive its ownership of
// the listener when another revision has been activated on the same port.
func (s *Service) ownsListener() bool {
	if !s.active {
		return false
	}
	s.binding.mu.RLock()
	defer s.binding.mu.RUnlock()
	return s.binding.current == s.state
}

// Prepare builds the candidate without exposing its routes to the accept
// loop. Reuse is allowed only for an existing, compatible listener.
func (s *Service) Prepare(ctx context.Context, reuse *Service) error {
	var existing *binding
	if reuse != nil {
		reuse.mu.Lock()
		if reuse.ownsListener() {
			existing = reuse.binding
		}
		reuse.mu.Unlock()
		if existing == nil {
			return os.ErrClosed
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.binding != nil {
		return errors.New("service already prepared")
	}
	return s.prepare(ctx, existing)
}

// TCPNoDelay applies to each accepted connection, and SendThrough only
// affects legacy outbound dialing. The remaining options require a rebind.
func listenerOptions(opts *network.InboundSocketOptions) network.InboundSocketOptions {
	if opts == nil {
		return network.InboundSocketOptions{}
	}
	o := *opts
	o.TCPNoDelay = false
	o.SendThrough = ""
	return o
}

func (s *Service) prepare(ctx context.Context, existing *binding) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.state.config.Validate(); err != nil {
		return err
	}
	state := *s.state
	cfg := *state.config
	if cfg.SocketOptions != nil {
		opts := *cfg.SocketOptions
		cfg.SocketOptions = &opts
	}
	state.ctx, state.config = ctx, &cfg
	var previous *minecraft.Outbound
	if existing != nil {
		existing.mu.RLock()
		current := existing.current
		existing.mu.RUnlock()
		if current == nil || current.config.Listen != cfg.Listen {
			return errors.New("cannot reuse a closed listener or a different port")
		}
		if current.config.Name == cfg.Name {
			previous = current.legacyOutbound
		}
		if listenerOptions(current.config.SocketOptions) != listenerOptions(cfg.SocketOptions) {
			return errors.New("changing listener SocketOptions on the same port requires a restart")
		}
	}
	if err := state.prepareAccess(); err != nil {
		return err
	}
	if existing == nil {
		lc := net.ListenConfig{Control: network.NewListenerControlFromOptions(cfg.SocketOptions)}
		if cfg.SocketOptions != nil {
			network.SetListenerTCPKeepAlive(&lc, cfg.SocketOptions.KeepAliveConfig())
			if cfg.SocketOptions.MultiPathTCP {
				network.SetListenerMultiPathTCP(&lc, true)
			}
		}
		socket, err := lc.Listen(ctx, "tcp", ":"+strconv.Itoa(int(cfg.Listen)))
		if err != nil {
			return common.Cause("start listening: ", err)
		}
		existing = &binding{socket: socket.(*net.TCPListener)}
	}
	if state.legacyOutbound != nil {
		state.legacyOutbound.ReuseOnlineCount(previous)
	}
	s.state, s.binding = &state, existing
	return nil
}

func (s *serviceState) prepareAccess() error {
	if s.router == nil {
		return errors.New("service router is not configured")
	}
	var err error
	s.legacyOutbound = nil
	s.ipAccessLists = nil
	// handle legacy modes
	if s.config.Minecraft != nil && s.config.TLSSniffing != nil {
		return errors.New("Minecraft and TLSSniffing are mutually exclusive in legacy mode")
	}
	if s.config.Minecraft != nil {
		mc := *s.config.Minecraft
		s.legacyOutbound, err = minecraft.NewOutbound(s.logger, &config.Outbound{
			Name:            "legacy-" + s.config.Name,
			TargetAddress:   s.config.TargetAddress,
			TargetPort:      s.config.TargetPort,
			RelayBufferSize: s.config.RelayBufferSize,
			Minecraft:       &mc,
			ProxyOptions:    s.config.Outbound,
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

	return nil
}

// Activate publishes the candidate for future connections. Existing sessions
// retain their state. A reused listener already owns an accept goroutine.
func (s *Service) Activate() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.binding == nil || s.active {
		return
	}
	b := s.binding
	b.mu.Lock()
	old := b.current
	b.current = s.state
	b.mu.Unlock()
	s.active = true
	if old == nil {
		s.state.logger.Info().Str("service", s.state.config.Name).Msg("Listening on " + b.socket.Addr().String())
		go b.listenLoop()
	} else if old.ownsPolicy && old.ipPolicy != s.state.ipPolicy {
		_ = old.ipPolicy.Close()
	}
}

// Abort discards an unpublished candidate. The current owner keeps its socket.
func (s *Service) Abort() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active {
		_ = s.closeLocked()
	}
}

// Reload keeps the standalone adapter API. Prepare the replacement before
// retiring the old port and preserve the dynamic policy on either path.
func (s *Service) Reload(ctx context.Context, newConfig *config.Service) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ownsListener() {
		return os.ErrClosed
	}
	next := NewService(s.state.logger, newConfig, s.state.statistics)
	next.state.router = s.state.router
	var reuse *binding
	if newConfig != nil && newConfig.Listen == s.state.config.Listen {
		reuse = s.binding
	}
	if err := next.prepare(ctx, reuse); err != nil {
		return err
	}
	next.state.ipPolicy, next.state.ownsPolicy = s.state.ipPolicy, s.state.ownsPolicy

	next.Activate()
	if reuse == nil {
		_ = s.binding.stop(s.state)
	}
	s.binding, s.state = next.binding, next.state
	return nil
}

// replaceState publishes small updates without modifying any connection's
// copy. A retired service cannot overwrite a newer owner's configuration.
func (s *Service) replaceState(next *serviceState) error {
	if s.active {
		s.binding.mu.Lock()
		defer s.binding.mu.Unlock()
		if s.binding.current != s.state {
			return os.ErrClosed
		}
		s.binding.current = next
	}
	s.state = next
	return nil
}

func (s *Service) UpdateRouter(router adapter.Router) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := *s.state
	next.router = router
	_ = s.replaceState(&next)
}

func (s *Service) SetIPPolicy(policy access.IPPolicy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active && !s.ownsListener() {
		return os.ErrClosed
	}
	return s.state.ipPolicy.Apply(policy, nil)
}

// stop closes a socket only for its current owner or the original candidate
// on a newly bound, unpublished port.
func (b *binding) stop(owner *serviceState) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.current != nil && b.current != owner {
		return nil
	}
	b.current = nil
	return b.socket.Close()
}

func (s *Service) closeLocked() error {
	var err error
	if s.binding != nil {
		err = s.binding.stop(s.state)
	}
	store := s.state.ipPolicy
	if s.state.ownsPolicy {
		_ = store.Close()
		store = &access.PolicyStore{}
	}
	s.state = &serviceState{
		config: s.state.config, logger: s.state.logger,
		router: s.state.router, statistics: s.state.statistics,
		ipPolicy: store, ownsPolicy: s.state.ownsPolicy,
	}
	s.binding, s.active = nil, false
	return err
}

func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closeLocked()
}
