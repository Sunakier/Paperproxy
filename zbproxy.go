package zbproxy

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/layou233/zbproxy/v3/adapter"
	"github.com/layou233/zbproxy/v3/common"
	"github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/set"
	"github.com/layou233/zbproxy/v3/common/stats"
	"github.com/layou233/zbproxy/v3/config"
	"github.com/layou233/zbproxy/v3/protocol"
	"github.com/layou233/zbproxy/v3/route"
	"github.com/layou233/zbproxy/v3/service"

	"github.com/phuslu/log"
)

type Options struct {
	Config             *config.Root
	LogWriter          log.Writer
	ConfigFilePath     string
	RuleRegistry       map[string]route.CustomRuleInitializer
	SnifferRegistry    map[string]protocol.SnifferFunc
	DisableReload      bool
	ListenPortOverride uint16
}

type Instance struct {
	ctx                context.Context
	logger             *log.Logger
	config             *config.Root
	router             *route.Router
	serviceMap         map[string]adapter.Service
	outboundMap        map[string]adapter.Outbound
	ruleRegistry       map[string]route.CustomRuleInitializer
	snifferRegistry    map[string]protocol.SnifferFunc
	statistics         *stats.Collector
	configMu           sync.Mutex
	managedUsersMu     sync.RWMutex
	managedUsers       set.StringSet
	managedUUIDs       set.StringSet
	managedIPMu        sync.RWMutex
	managedIPPolicy    *access.IPPolicy
	listenPortOverride uint16
}

func NewInstance(ctx context.Context, options Options) (*Instance, error) {
	instance := &Instance{
		ctx: ctx,
		logger: &log.Logger{
			TimeFormat: "15:04:05",
			Writer:     options.LogWriter,
		},
		config:             options.Config,
		statistics:         stats.NewCollector(),
		listenPortOverride: options.ListenPortOverride,
		ruleRegistry:       options.RuleRegistry,
		snifferRegistry:    options.SnifferRegistry,
	}
	if options.LogWriter == nil {
		instance.logger.Writer = &log.ConsoleWriter{
			ColorOutput:    true,
			EndWithMessage: true,
		}
	}
	if options.Config == nil {
		if options.ConfigFilePath != "" {
			newConfig, err := config.LoadConfigFromFile(
				ctx, options.ConfigFilePath, !options.DisableReload, instance.logger)
			if err != nil {
				return nil, err
			}
			instance.config = newConfig
			if !options.DisableReload {
				// configure handler here
				// if you provide config directly from option
				// then configure it by yourself like this
				newConfig.SetUpdateHandler(instance.UpdateConfig)
			}
		} else {
			return nil, errors.New("no config provided for ZBProxy")
		}
	}
	instance.logger.Level = instance.config.Log.Level

	return instance, nil
}

func (i *Instance) Logger() *log.Logger {
	return i.logger
}

func (i *Instance) Router() *route.Router {
	return i.router
}

func (i *Instance) Config() *config.Root {
	return i.config
}

func (i *Instance) Stats() *stats.Collector {
	return i.statistics
}

func cloneIPPolicy(policy access.IPPolicy) access.IPPolicy {
	policy.Allow = append([]string(nil), policy.Allow...)
	policy.Block = append([]string(nil), policy.Block...)
	policy.AllowCountries = append([]string(nil), policy.AllowCountries...)
	policy.BlockCountries = append([]string(nil), policy.BlockCountries...)
	return policy
}

// ApplyIPPolicy replaces the runtime IP and country policy on every inbound
// service. Rejected clients are closed before protocol sniffing, so they never
// receive a Minecraft MOTD.
func (i *Instance) ApplyIPPolicy(policy access.IPPolicy) error {
	matcher, err := access.NewIPPolicyMatcher(policy)
	if err != nil {
		return err
	}
	_ = matcher.Close()
	i.configMu.Lock()
	defer i.configMu.Unlock()
	policy = cloneIPPolicy(policy)
	i.managedIPMu.Lock()
	i.managedIPPolicy = &policy
	i.managedIPMu.Unlock()
	if i.config == nil {
		return errors.New("no config provided for ZBProxy")
	}
	i.config.WebUI.IPPolicy = policy
	for _, service := range i.serviceMap {
		if controller, ok := service.(interface{ SetIPPolicy(access.IPPolicy) error }); ok {
			if err = controller.SetIPPolicy(policy); err != nil {
				return err
			}
		}
	}
	return nil
}

func (i *Instance) managedIPPolicySnapshot() *access.IPPolicy {
	i.managedIPMu.RLock()
	defer i.managedIPMu.RUnlock()
	if i.managedIPPolicy == nil {
		return nil
	}
	policy := cloneIPPolicy(*i.managedIPPolicy)
	return &policy
}

// ApplyManagedUsers updates the built-in users list used by a NameAccess
// policy whose ListTags contains "users". The list is replaced atomically at
// the configuration level and existing outbounds are reloaded immediately.
func (i *Instance) ApplyManagedUsers(names []string) error {
	return i.ApplyManagedUserData(names, nil)
}

// ApplyManagedUserUUIDs updates the UUID list maintained by the WebUI. It can
// be referenced from Minecraft.UUIDAccess with the "user-uuids" tag.
func (i *Instance) ApplyManagedUserUUIDs(uuids []string) error {
	return i.ApplyManagedUserData(nil, uuids)
}

func (i *Instance) ApplyManagedUserData(names, uuids []string) error {
	i.managedUsersMu.Lock()
	if names != nil {
		i.managedUsers = set.NewStringSetFromSlice(names)
	}
	if uuids != nil {
		i.managedUUIDs = set.NewStringSetFromSlice(uuids)
	}
	i.managedUsersMu.Unlock()
	if i.config == nil {
		return errors.New("no config provided for ZBProxy")
	}
	i.configMu.Lock()
	defer i.configMu.Unlock()
	if i.config.Lists == nil {
		i.config.Lists = make(map[string]set.StringSet)
	}
	if names != nil {
		i.config.Lists["users"] = set.NewStringSetFromSlice(names)
	}
	if uuids != nil {
		i.config.Lists["user-uuids"] = set.NewStringSetFromSlice(uuids)
	}
	if i.router != nil {
		return i.updateConfigLocked()
	}
	return nil
}

func (i *Instance) managedUsersSnapshot() set.StringSet {
	i.managedUsersMu.RLock()
	defer i.managedUsersMu.RUnlock()
	if i.managedUsers == nil {
		return nil
	}
	copyList := make(set.StringSet, len(i.managedUsers))
	for name := range i.managedUsers {
		copyList[name] = struct{}{}
	}
	return copyList
}

func (i *Instance) managedUUIDsSnapshot() set.StringSet {
	i.managedUsersMu.RLock()
	defer i.managedUsersMu.RUnlock()
	if i.managedUUIDs == nil {
		return nil
	}
	copyList := make(set.StringSet, len(i.managedUUIDs))
	for uuid := range i.managedUUIDs {
		copyList[uuid] = struct{}{}
	}
	return copyList
}

func (i *Instance) Start() error {
	var err error
	startTime := time.Now()
	i.applyListenPortOverride()
	if err = i.config.WebUI.Validate(); err != nil {
		return common.Cause("validate WebUI config: ", err)
	}

	// initialize outbounds
	outboundMap := make(map[string]adapter.Outbound, len(i.config.Outbounds))
	for _, outboundConfig := range i.config.Outbounds {
		if err = outboundConfig.Validate(); err != nil {
			return common.Cause("validate outbound ["+outboundConfig.Name+"]: ", err)
		}
		var outbound adapter.Outbound
		outbound, err = protocol.NewOutbound(i.logger, outboundConfig)
		if err != nil {
			return common.Cause("initialize outbound ["+outboundConfig.Name+"]: ", err)
		}
		outboundMap[outbound.Name()] = outbound
	}
	i.outboundMap = outboundMap

	// initialize router
	i.router = &route.Router{}
	err = i.router.Initialize(i.ctx, i.logger, route.RouterOptions{
		Config:          &i.config.Router,
		OutboundMap:     outboundMap,
		ListMap:         i.config.Lists,
		RuleRegistry:    i.ruleRegistry,
		SnifferRegistry: i.snifferRegistry,
	})
	if err != nil {
		return common.Cause("initialize router: ", err)
	}
	for _, outbound := range outboundMap {
		err = outbound.PostInitialize(i.router, i.router)
		if err != nil {
			return common.Cause("post initialize outbound ["+outbound.Name()+"]: ", err)
		}
	}

	// initialize services
	i.serviceMap = make(map[string]adapter.Service, len(i.config.Services))
	for _, serviceConfig := range i.config.Services {
		if err = serviceConfig.Validate(); err != nil {
			return common.Cause("validate service ["+serviceConfig.Name+"]: ", err)
		}
		newService := service.NewService(i.logger, serviceConfig, i.statistics)
		newService.UpdateRouter(i.router)
		err = newService.Start(i.ctx)
		if err != nil {
			return common.Cause("start service ["+serviceConfig.Name+"]: ", err)
		}
		if policy := i.managedIPPolicySnapshot(); policy != nil {
			if err = newService.SetIPPolicy(*policy); err != nil {
				return common.Cause("apply IP policy to service ["+serviceConfig.Name+"]: ", err)
			}
		}
		i.serviceMap[serviceConfig.Name] = newService
	}

	i.logger.Info().Str("duration", time.Now().Sub(startTime).String()).Msg("ZBProxy started")
	return nil
}

func (i *Instance) Reload() bool {
	return i.config.Reload()
}

func (i *Instance) UpdateConfig() {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	if err := i.updateConfigLocked(); err != nil {
		i.logger.Error().Err(err).Msg("Error when updating configuration")
	}
}

func (i *Instance) updateConfig() error {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	return i.updateConfigLocked()
}

func (i *Instance) updateConfigLocked() error {
	i.applyListenPortOverride()
	if err := i.config.WebUI.Validate(); err != nil {
		return common.Cause("validate WebUI config: ", err)
	}
	if managedUsers := i.managedUsersSnapshot(); managedUsers != nil {
		if i.config.Lists == nil {
			i.config.Lists = make(map[string]set.StringSet)
		}
		i.config.Lists["users"] = managedUsers
	}
	if managedUUIDs := i.managedUUIDsSnapshot(); managedUUIDs != nil {
		if i.config.Lists == nil {
			i.config.Lists = make(map[string]set.StringSet)
		}
		i.config.Lists["user-uuids"] = managedUUIDs
	}
	for _, outboundConfig := range i.config.Outbounds {
		if err := outboundConfig.Validate(); err != nil {
			return common.Cause("validate outbound ["+outboundConfig.Name+"]: ", err)
		}
	}
	for _, serviceConfig := range i.config.Services {
		if err := serviceConfig.Validate(); err != nil {
			return common.Cause("validate service ["+serviceConfig.Name+"]: ", err)
		}
	}
	// update outbounds
	newOutboundMap := make(map[string]adapter.Outbound, len(i.config.Outbounds))
	for _, outboundConfig := range i.config.Outbounds {
		if oldOutbound, ok := i.outboundMap[outboundConfig.Name]; ok {
			err := oldOutbound.Reload(adapter.OutboundReloadOptions{
				Router: i.router,
				Config: outboundConfig,
				Lists:  i.config.Lists,
			})
			if err != nil {
				return common.Cause("update outbound ["+outboundConfig.Name+"]: ", err)
			}
			newOutboundMap[outboundConfig.Name] = oldOutbound
		} else {
			newOutbound, err := protocol.NewOutbound(i.logger, outboundConfig)
			if err != nil {
				return common.Cause("initialize outbound ["+outboundConfig.Name+"]: ", err)
			}
			newOutboundMap[outboundConfig.Name] = newOutbound
		}
	}

	// update router
	err := i.router.UpdateConfig(route.RouterOptions{
		Config:          &i.config.Router,
		OutboundMap:     newOutboundMap,
		ListMap:         i.config.Lists,
		RuleRegistry:    i.ruleRegistry,
		SnifferRegistry: i.snifferRegistry,
	})
	if err != nil {
		return common.Cause("update router: ", err)
	}

	// update services
	newServiceMap := make(map[string]adapter.Service, len(i.config.Services))
	for _, serviceConfig := range i.config.Services {
		if oldService, ok := i.serviceMap[serviceConfig.Name]; ok {
			err = oldService.Reload(i.ctx, serviceConfig)
			if err != nil {
				return common.Cause("update service ["+serviceConfig.Name+"]: ", err)
			}
			newServiceMap[serviceConfig.Name] = oldService
		} else {
			newService := service.NewService(i.logger, serviceConfig, i.statistics)
			newService.UpdateRouter(i.router)
			err = newService.Start(i.ctx)
			if err != nil {
				return common.Cause("initialize service ["+serviceConfig.Name+"]: ", err)
			}
			if policy := i.managedIPPolicySnapshot(); policy != nil {
				if err = newService.SetIPPolicy(*policy); err != nil {
					return common.Cause("apply IP policy to service ["+serviceConfig.Name+"]: ", err)
				}
			}
			newServiceMap[serviceConfig.Name] = newService
		}
	}

	i.outboundMap = newOutboundMap
	i.serviceMap = newServiceMap
	return nil
}

func (i *Instance) applyListenPortOverride() {
	if i.listenPortOverride == 0 || i.config == nil {
		return
	}
	for _, service := range i.config.Services {
		if service != nil {
			service.Listen = i.listenPortOverride
		}
	}
}
