package route

import (
	"context"
	"errors"
	"fmt"
	"github.com/layou233/zbproxy/v3/common/mcprotocol"
	"github.com/layou233/zbproxy/v3/lines"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/layou233/zbproxy/v3/adapter"
	"github.com/layou233/zbproxy/v3/common"
	"github.com/layou233/zbproxy/v3/common/bufio"
	"github.com/layou233/zbproxy/v3/common/set"
	"github.com/layou233/zbproxy/v3/config"
	"github.com/layou233/zbproxy/v3/protocol"

	"github.com/phuslu/log"
)

type RouterOptions struct {
	Lines           *lines.Runtime
	Config          *config.Router
	OutboundMap     map[string]adapter.Outbound
	ListMap         map[string]set.StringSet
	RuleRegistry    map[string]CustomRuleInitializer
	SnifferRegistry map[string]protocol.SnifferFunc
}

type Router struct {
	lines           *lines.Runtime
	access          sync.RWMutex
	ctx             context.Context
	logger          *log.Logger
	outboundMap     map[string]adapter.Outbound
	listMap         map[string]set.StringSet
	ruleRegistry    map[string]CustomRuleInitializer
	snifferRegistry map[string]protocol.SnifferFunc
	rules           []Rule
	defaultOutbound adapter.Outbound
	started         bool
}

var _ adapter.Router = (*Router)(nil)

func (r *Router) Initialize(ctx context.Context, logger *log.Logger, options RouterOptions) error {
	if r.started {
		return errors.New("already initialized")
	}
	rules := make([]Rule, 0, len(options.Config.Rules))
	for i, ruleConfig := range options.Config.Rules {
		if ruleConfig == nil {
			return fmt.Errorf("nil rule at index %d", i)
		}
		if ruleConfig.Outbound != "" {
			if _, err := r.findOutboundByName(options.OutboundMap, ruleConfig.Outbound); err != nil {
				return fmt.Errorf("rule %d: %w", i, err)
			}
		}
		for _, sniff := range ruleConfig.Sniff {
			if sniff != protocol.SniffTypeAll && sniff != protocol.SniffTypeMinecraft && options.SnifferRegistry[sniff] == nil {
				return fmt.Errorf("unsupported sniffer %q", sniff)
			}
		}
		rule, err := NewRule(logger, ruleConfig, options.ListMap, options.RuleRegistry)
		if err != nil {
			return fmt.Errorf("initialize rule [index=%d]: %w", i, err)
		}
		rules = append(rules, rule)
	}
	if options.Config.DefaultOutbound != "" {
		defaultOutbound, err := r.findOutboundByName(options.OutboundMap, options.Config.DefaultOutbound)
		if err != nil {
			return common.Cause("default outbound is not found: ", err)
		}
		r.defaultOutbound = defaultOutbound
	} else {
		r.defaultOutbound, _ = protocol.NewOutbound(r.logger, &config.Outbound{
			Name: "default",
		})
		r.defaultOutbound.PostInitialize(r, r) // this is dangerous since the router is not fully initialized yet
	}
	r.ctx = ctx
	r.lines = options.Lines
	r.logger = logger
	r.outboundMap = options.OutboundMap
	r.listMap = options.ListMap
	r.ruleRegistry = options.RuleRegistry
	r.snifferRegistry = options.SnifferRegistry
	r.rules = rules
	r.started = true
	return nil
}

func (r *Router) HandleConnection(conn net.Conn, metadata *adapter.Metadata) {
	r.access.RLock()
	cachedConn := bufio.NewCachedConn(conn)
	outbound := r.defaultOutbound
	for i, rule := range r.rules {
		match := rule.Match(metadata)
		if match {
			r.logger.Trace().Str("id", metadata.ConnectionID).Int("rule_index", i).Msg("Rule matched")
			ruleConfig := rule.Config()
			// handle sniff
			if len(ruleConfig.Sniff) > 0 {
				protocol.Sniff(r.logger, cachedConn, metadata, r.snifferRegistry, ruleConfig.Sniff...)
				metadata.UpdateStatsIdentity()
			}
			// handle rewrite
			if ruleConfig.Rewrite.TargetAddress != "" {
				metadata.DestinationHostname = ruleConfig.Rewrite.TargetAddress
			}
			if ruleConfig.Rewrite.TargetPort > 0 {
				metadata.DestinationPort = ruleConfig.Rewrite.TargetPort
			}
			if ruleConfig.Rewrite.Minecraft != nil {
				if metadata.Minecraft == nil {
					r.logger.Debug().Str("id", metadata.ConnectionID).Int("rule_index", i).Msg("No Minecraft metadata, skipped rewrite")
				} else {
					if ruleConfig.Rewrite.Minecraft.Hostname != "" {
						metadata.Minecraft.RewrittenDestination = ruleConfig.Rewrite.Minecraft.Hostname
					}
					if ruleConfig.Rewrite.Minecraft.Port > 0 {
						metadata.Minecraft.RewrittenPort = ruleConfig.Rewrite.Minecraft.Port
					}
					if ruleConfig.Rewrite.Minecraft.Intent > 0 {
						metadata.Minecraft.NextState = ruleConfig.Rewrite.Minecraft.Intent
					}
				}
			}
			// handle outbound
			if ruleConfig.Outbound != "" {
				var err error
				outbound, err = r.FindOutboundByName(ruleConfig.Outbound)
				if err != nil {
					r.logger.Error().Str("id", metadata.ConnectionID).Int("rule_index", i).
						Err(err).Msg("Failed to find outbound")
					conn.Close()
					r.access.RUnlock()
					return
				}
				break
			}
		}
	}

	metadata.Line = r.lines.Choose(metadata.ServiceName, metadata.Minecraft == nil || metadata.Minecraft.NextState != mcprotocol.IntentStatus)
	if choice := metadata.Line; choice != nil {
		metadata.DestinationHostname, metadata.DestinationPort = choice.Host, choice.Port
		if metadata.Minecraft != nil {
			metadata.Minecraft.RewrittenDestination = choice.Host
			metadata.Minecraft.RewrittenPort = choice.Port
		}
	}
	if injectOutbound, isInject := outbound.(adapter.InjectOutbound); isInject {
		r.access.RUnlock()
		err := injectOutbound.InjectConnection(r.ctx, cachedConn, metadata)
		var logger *log.Entry
		if err == nil {
			logger = r.logger.Info()
		} else {
			logger = r.logger.Warn()
		}
		logger = logger.Str("id", metadata.ConnectionID).Str("outbound", outbound.Name())
		if err != nil {
			logger = logger.Err(err)
		}
		logger.Msg("Handled outbound connection")
		cachedConn.Close()
		return
	} else if metadata.DestinationHostname != "" && metadata.DestinationPort > 0 {
		address := net.JoinHostPort(metadata.DestinationHostname, strconv.FormatUint(uint64(metadata.DestinationPort), 10))
		egress := ""
		var destinationConn net.Conn
		var err error
		metadata.Stats.SetKind("tcp")
		start := time.Now()
		if choice := metadata.Line; choice != nil {
			address, egress = choice.Address, choice.Egress
			destinationConn, err = choice.Dialer.DialContext(r.ctx, "tcp", address)
		} else {
			if plain, ok := outbound.(*protocol.Plain); ok {
				egress = plain.Egress()
			}
			destinationConn, err = adapter.DialContextWithMetadata(outbound, r.ctx, "tcp", address, metadata)
		}
		metadata.Stats.SetRoute(outbound.Name(), address, egress)
		metadata.Stats.SetDial(time.Since(start), err)
		if err != nil {
			r.logger.Warn().Str("id", metadata.ConnectionID).Str("outbound", outbound.Name()).
				Err(err).Msg("Failed to dial outbound connection")
			r.access.RUnlock()
			cachedConn.Close()
			return
		}
		r.access.RUnlock()
		bufferSize := metadata.RelayBufferSize
		if bufferSize <= 0 {
			if sizedOutbound, ok := outbound.(interface{ RelayBufferSize() int }); ok {
				bufferSize = sizedOutbound.RelayBufferSize()
			}
		}
		err = bufio.CopyConnWithBufferAndTracker(destinationConn, cachedConn, bufferSize, metadata.Stats)
		var logger *log.Entry
		if err == nil {
			logger = r.logger.Info()
		} else {
			logger = r.logger.Warn()
		}
		logger = logger.Str("id", metadata.ConnectionID).Str("outbound", outbound.Name())
		if err != nil {
			logger = logger.Err(err)
		}
		logger.Msg("Handled outbound connection")
		cachedConn.Close()
		return
	}
	r.logger.Info().Str("id", metadata.ConnectionID).Msg("Closed leaked connection")
	cachedConn.Close()
	r.access.RUnlock()
}

func (r *Router) FindOutboundByName(name string) (adapter.Outbound, error) {
	return r.findOutboundByName(r.outboundMap, name)
}

func (r *Router) findOutboundByName(outboundMap map[string]adapter.Outbound, name string) (adapter.Outbound, error) {
	switch name {
	case "REJECT":
		return rejectOutbound{}, nil
	case "RESET":
		return resetOutbound{}, nil
	}
	if outboundMap == nil {
		return nil, errors.New("outbounds are not initialized")
	}
	outbound, ok := outboundMap[name]
	if !ok {
		return nil, fmt.Errorf("outbound not found [%s]", name)
	}
	return outbound, nil
}

func (r *Router) FindListsByTag(tags []string) ([]set.StringSet, error) {
	if r.listMap == nil {
		return nil, errors.New("lists are not initialized")
	}
	lists := make([]set.StringSet, 0, len(tags))
	for _, tag := range tags {
		list, ok := r.listMap[tag]
		if !ok {
			return nil, fmt.Errorf("list not found [%s]", tag)
		}
		lists = append(lists, list)
	}
	return lists, nil
}

func (r *Router) UpdateConfig(newOptions RouterOptions) error {
	r.access.Lock()
	defer r.access.Unlock()
	r.started = false
	return r.Initialize(r.ctx, r.logger, newOptions)
}
