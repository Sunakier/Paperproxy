package zbproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"sync"
	"time"

	"github.com/layou233/zbproxy/v3/adapter"
	"github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/set"
	"github.com/layou233/zbproxy/v3/common/stats"
	"github.com/layou233/zbproxy/v3/config"
	"github.com/layou233/zbproxy/v3/lines"
	"github.com/layou233/zbproxy/v3/protocol"
	"github.com/layou233/zbproxy/v3/protocol/minecraft"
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
	services           map[uint16]*service.Service
	lineRuntime        *lines.Runtime
	stopProbes         context.CancelFunc
	revision           uint64
	watch              bool
	ruleRegistry       map[string]route.CustomRuleInitializer
	snifferRegistry    map[string]protocol.SnifferFunc
	statistics         *stats.Collector
	configMu           sync.Mutex
	managedUsers       set.StringSet
	managedUUIDs       set.StringSet
	managedIPMu        sync.RWMutex
	managedIPPolicy    *access.IPPolicy
	listenPortOverride uint16
}

func NewInstance(ctx context.Context, options Options) (*Instance, error) {
	instance := &Instance{
		ctx:   ctx,
		watch: options.Config == nil && !options.DisableReload,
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
				ctx, options.ConfigFilePath, false, instance.logger)
			if err != nil {
				return nil, err
			}
			instance.config = newConfig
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
	i.configMu.Lock()
	defer i.configMu.Unlock()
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
	for _, controller := range i.services {
		if err = controller.SetIPPolicy(policy); err != nil {
			return err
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

	i.configMu.Lock()
	defer i.configMu.Unlock()
	oldNames, oldIDs := i.managedUsers, i.managedUUIDs
	if names != nil {
		i.managedUsers = set.NewStringSetFromSlice(names)
	}
	if uuids != nil {
		i.managedUUIDs = set.NewStringSetFromSlice(uuids)
	}
	if i.router != nil {
		if err := i.applyLocked(i.config, false); err != nil {
			i.managedUsers, i.managedUUIDs = oldNames, oldIDs
			return err
		}
	}
	return nil
}

func (i *Instance) Start() error {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	if i.router != nil {
		return errors.New("instance already started")
	}
	if i.watch {
		if err := i.config.Watch(i.reloadFile); err != nil {
			return err
		}
	}
	if err := i.applyLocked(i.config, false); err != nil {
		if i.watch {
			_ = i.config.Close()
		}
		return err
	}
	return nil
}

func (i *Instance) Reload() bool { return i.config.Reload() }

func (i *Instance) reloadFile() error {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	if i.ctx.Err() != nil || i.services == nil {
		return nil
	}
	next, err := i.config.ReadCandidate(false)
	if err != nil || next == nil {
		return err
	}
	return i.applyLocked(next, false)
}

func (i *Instance) UpdateConfig() {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	if err := i.applyLocked(i.config, false); err != nil {
		i.logger.Error().Err(err).Msg("Error when updating configuration")
	}
}

func (i *Instance) Close() {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	if i.stopProbes != nil {
		i.stopProbes()
	}
	for _, s := range i.services {
		_ = s.Close()
	}
	i.services = nil
	_ = i.config.Close()
	_ = i.statistics.Close()
}

func (i *Instance) effectivePort(root *config.Root, s *config.Service) uint16 {
	// Keep the original single-service Compose override. Explicit Lines
	// entries always own their port, including after saving the preset.
	if i.listenPortOverride != 0 && len(root.Services) == 1 {
		return i.listenPortOverride
	}
	return s.Listen
}

func (i *Instance) planFor(root *config.Root) lines.Plan {
	if root.Lines != nil {
		return *root.Lines
	}
	if root.IsPreset() {
		s := root.Services[0]
		target := root.Outbounds[0]
		return lines.Plan{Entries: []lines.Entry{{Name: s.Name, Listen: i.effectivePort(root, s), Protocol: "minecraft", Strategy: "first", Upstreams: []lines.Upstream{{Host: target.TargetAddress, Port: target.TargetPort}}}}}
	}
	return lines.Plan{}
}

// Build runtime-only rules. The original JSON configuration, including custom
// routing, remains independent of the generated listeners and MC rewrites.
func (i *Instance) prepareRouter(root *config.Root, runtime *lines.Runtime) (*route.Router, []*config.Service, error) {
	lists := make(map[string]set.StringSet, len(root.Lists)+2)
	for k, v := range root.Lists {
		lists[k] = v
	}
	if i.managedUsers != nil {
		lists["users"] = i.managedUsers
	}
	if i.managedUUIDs != nil {
		lists["user-uuids"] = i.managedUUIDs
	}
	var services []*config.Service
	for _, s := range root.Services {
		if err := s.Validate(); err != nil {
			return nil, nil, err
		}
		value := *s
		value.Listen = i.effectivePort(root, s)
		services = append(services, &value)
	}
	routerConfig := root.Router
	var managedRules []*config.Rule
	outs := append([]*config.Outbound(nil), root.Outbounds...)
	if root.Lines != nil {
		for _, entry := range root.Lines.Entries {
			s := &config.Service{Name: entry.Name, Listen: entry.Listen}
			services = append(services, s)
			out := &config.Outbound{Name: "line/" + entry.Name}
			param, _ := json.Marshal(entry.Name)
			rule := &config.Rule{Type: config.RuleTypeServiceName, Parameter: param, Outbound: out.Name}
			if entry.Protocol == "minecraft" {
				rule.Sniff = []string{"minecraft"}
				out.Minecraft = &config.MinecraftService{IgnoreSRVRedirect: true}
				if entry.UsersOnly {
					out.Minecraft.NameAccess.Mode = "allow"
					out.Minecraft.NameAccess.LowerCase = true
					out.Minecraft.NameAccess.ListTags = []string{"users"}
				}
			}
			managedRules = append(managedRules, rule)
			outs = append(outs, out)
		}
	}
	routerConfig.Rules = append(managedRules, root.Router.Rules...)
	outMap := make(map[string]adapter.Outbound, len(outs))
	deps := make(map[string]string)
	for _, o := range outs {
		if err := o.Validate(); err != nil {
			return nil, nil, err
		}
		if o.Name == "" || o.Name == "RESET" || o.Name == "REJECT" || outMap[o.Name] != nil {
			return nil, nil, fmt.Errorf("出站名称无效或重复 %q", o.Name)
		}
		// PostInitialize expands MOTD templates, so give it its own copy.
		value := *o
		if o.Minecraft != nil {
			mc := *o.Minecraft
			value.Minecraft = &mc
		}
		outbound, err := protocol.NewOutbound(i.logger, &value)
		if err != nil {
			return nil, nil, err
		}
		if mc, ok := outbound.(*minecraft.Outbound); ok && i.router != nil {
			previous, _ := i.router.FindOutboundByName(o.Name)
			if old, ok := previous.(*minecraft.Outbound); ok {
				mc.ReuseOnlineCount(old)
			}
		}
		outMap[o.Name] = outbound
		deps[o.Name] = o.Dialer
	}
	for name := range deps {
		seen := map[string]bool{}
		for current := name; current != ""; current = deps[current] {
			if seen[current] {
				return nil, nil, fmt.Errorf("出站拨号循环 %s", current)
			}
			seen[current] = true
		}
	}
	router := &route.Router{}
	err := router.Initialize(i.ctx, i.logger, route.RouterOptions{
		Config: &routerConfig, OutboundMap: outMap, ListMap: lists,
		RuleRegistry: i.ruleRegistry, SnifferRegistry: i.snifferRegistry, Lines: runtime,
	})
	if err != nil {
		return nil, nil, err
	}
	for name, out := range outMap {
		if err = out.PostInitialize(router, router); err != nil {
			return nil, nil, fmt.Errorf("初始化出站 %s: %w", name, err)
		}
	}
	return router, services, nil
}

func (i *Instance) applyLocked(root *config.Root, persist bool) error {
	start := time.Now()
	if err := root.WebUI.Validate(); err != nil {
		return err
	}
	plan := i.planFor(root)
	runtime := i.lineRuntime
	rebuild := runtime == nil || !reflect.DeepEqual(plan, i.planFor(i.config))
	if rebuild {
		var err error
		runtime, err = lines.New(plan)
		if err != nil {
			return err
		}
	}
	// The untouched preset still serves its local MOTD until the first save.
	managed := runtime
	if root.Lines == nil {
		managed = nil
	}
	router, configs, err := i.prepareRouter(root, managed)
	if err != nil {
		return err
	}
	pending := make(map[uint16]*service.Service)
	names := map[string]bool{}
	defer func() {
		for _, s := range pending {
			s.Abort()
		}
	}()
	for _, cfg := range configs {
		if cfg.Name == "" || names[cfg.Name] || cfg.Listen == 0 || pending[cfg.Listen] != nil {
			return fmt.Errorf("入口名称或端口无效或重复 %q :%d", cfg.Name, cfg.Listen)
		}
		names[cfg.Name] = true
		s := service.NewService(i.logger, cfg, i.statistics)
		pending[cfg.Listen] = s
		s.UpdateRouter(router)
		if policy := i.managedIPPolicySnapshot(); policy != nil {
			if err = s.SetIPPolicy(*policy); err != nil {
				return err
			}
		}
		if err = s.Prepare(i.ctx, i.services[cfg.Listen]); err != nil {
			return fmt.Errorf("入口 %s :%d: %w", cfg.Name, cfg.Listen, err)
		}
	}
	if persist {
		if err = i.config.Save(root); err != nil {
			return err
		}
	}
	for _, s := range pending {
		s.Activate()
	}
	for port, s := range i.services {
		if pending[port] == nil {
			_ = s.Close()
		}
	}
	i.router, i.services = router, pending
	pending = nil
	if root != i.config || i.revision == 0 {
		i.revision = uint64(time.Now().UnixNano())
	}
	if root != i.config {
		i.config.Adopt(root)
	}
	if rebuild {
		if i.stopProbes != nil {
			i.stopProbes()
		}
		var ctx context.Context
		ctx, i.stopProbes = context.WithCancel(i.ctx)
		i.lineRuntime = runtime
		runtime.Run(ctx)
	}

	i.logger.Info().Int("listeners", len(i.services)).Str("duration", time.Since(start).String()).Msg("Paperproxy configuration active")
	return nil
}

func (i *Instance) LineRuntime() *lines.Runtime {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	return i.lineRuntime
}

func (i *Instance) lineViewLocked() lines.View {
	view := lines.View{Plan: i.planFor(i.config).Redacted(), Revision: strconv.FormatUint(i.revision, 10), Preset: i.config.IsPreset(), Results: i.lineRuntime.Results(), Unmanaged: []lines.Listener{}}
	if !view.Preset {
		for _, s := range i.config.Services {
			view.Unmanaged = append(view.Unmanaged, lines.Listener{Name: s.Name, Listen: i.effectivePort(i.config, s)})
		}
	}
	return view
}

func (i *Instance) Lines() lines.View {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	return i.lineViewLocked()
}

func (i *Instance) SaveLines(revision string, plan lines.Plan) (lines.View, error) {
	i.configMu.Lock()
	defer i.configMu.Unlock()
	if revision != strconv.FormatUint(i.revision, 10) {
		return lines.View{}, lines.ErrStale
	}
	if plan.Entries == nil || plan.Egresses == nil {
		return lines.View{}, errors.New("请提供完整的入口与出口列表")
	}
	plan.RestorePasswords(i.planFor(i.config))
	next, err := i.config.WithLines(plan)
	if err != nil {
		return lines.View{}, err
	}
	if err = i.applyLocked(next, true); err != nil {
		return lines.View{}, err
	}
	return i.lineViewLocked(), nil
}
