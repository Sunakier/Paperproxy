package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/layou233/zbproxy/v3/common"
	"github.com/layou233/zbproxy/v3/common/jsonx"
	"github.com/layou233/zbproxy/v3/common/set"
	"github.com/layou233/zbproxy/v3/lines"

	"github.com/fsnotify/fsnotify"
	"github.com/phuslu/log"
)

type _Root struct {
	Log       Log
	Services  []*Service
	Router    Router
	Outbounds []*Outbound
	Lists     map[string]set.StringSet
	WebUI     WebUI
	Lines     *lines.Plan `json:",omitempty"`
}

type Root struct {
	Log       Log
	Services  []*Service
	Router    Router
	Outbounds []*Outbound
	Lists     map[string]set.StringSet
	WebUI     WebUI
	Lines     *lines.Plan `json:",omitempty"`

	ctx           context.Context
	logger        *log.Logger
	filePath      string
	watcher       *fsnotify.Watcher
	reloadChan    chan struct{}
	updateHandler func()
	reloadHandler func() error
	source        []byte
	closeOnce     sync.Once
}

// Preserve legacy top-level extensions but never ignore a misspelled
// field in Lines: a typo in egress must not turn a proxy into a direct dial.
func (r *_Root) UnmarshalJSON(data []byte) error {
	type raw _Root
	var v struct {
		*raw
		Lines json.RawMessage
	}
	v.raw = (*raw)(r)
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if len(v.Lines) > 0 {
		dec := json.NewDecoder(bytes.NewReader(v.Lines))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&r.Lines); err != nil {
			return fmt.Errorf("Lines: %w", err)
		}
		if r.Lines == nil || r.Lines.Entries == nil {
			return errors.New("Lines.entries 必须为数组")
		}
	}
	if r.Lines == nil && r.Services == nil {
		return errors.New("配置缺少 Services 或 Lines.entries")
	}
	return nil
}

func (r *_Root) validate() error {
	if r.Lines != nil {
		if err := r.Lines.Validate(); err != nil {
			return err
		}
	}
	if err := r.WebUI.Validate(); err != nil {
		return err
	}
	for _, service := range r.Services {
		if err := service.Validate(); err != nil {
			return err
		}
	}
	for _, outbound := range r.Outbounds {
		if err := outbound.Validate(); err != nil {
			return err
		}
	}
	return nil
}

func (r *Root) WatcherEnabled() bool {
	return r.watcher != nil
}

// SetUpdateHandler sets a function that would be called
// after the config reloading.
func (r *Root) SetUpdateHandler(handler func()) {
	r.updateHandler = handler
}

// Reload tries to reload the config and returns false if another reloading is on the way.
// Only takes effect when watcher is enabled.
func (r *Root) Reload() bool {
	if r.reloadChan == nil {
		return false
	}
	select {
	case r.reloadChan <- struct{}{}:
		return true
	default:
		return false
	}
}

func (r *Root) Close() (err error) {
	r.closeOnce.Do(func() {
		if r.watcher != nil {
			err = r.watcher.Close()
		}
	})
	return
}

func (r *Root) reloadEventLoop() {
	for {
		select {
		case _, ok := <-r.reloadChan:
			if !ok {
				return
			}
			r.logger.Debug().Msg("Config reload triggered manually")
		case event, ok := <-r.watcher.Events:
			if !ok {
				return
			}
			if filepath.Clean(event.Name) != r.filePath || event.Op&(fsnotify.Write|fsnotify.Create|fsnotify.Rename) == 0 {
				continue
			}
			r.logger.Debug().Str("operation", event.Op.String()).Msg("Config update detected")
		case err, ok := <-r.watcher.Errors:
			if ok {
				r.logger.Debug().Err(err).Msg("Error when listening reload events")
			}
			return
		case <-r.ctx.Done():
			r.logger.Debug().Err(r.ctx.Err()).Msg("Closing config watcher")
			r.Close()
			return
		}
		startTime := time.Now()
		if r.reloadHandler != nil {
			if err := r.reloadHandler(); err != nil {
				r.logger.Error().Err(err).Msg("Failed to apply config, previous version kept")
			}
			continue
		}

		var rawConfig _Root
		err := loadContent(&rawConfig, r.filePath)
		if err != nil {
			r.logger.Error().Err(err).Msg("Error when loading content from file")
			continue
		}
		if err = rawConfig.validate(); err != nil {
			r.logger.Error().Err(err).Msg("Error when validating reloaded config")
			continue
		}

		r.Log = rawConfig.Log
		r.Services = rawConfig.Services
		r.Router = rawConfig.Router
		r.Outbounds = rawConfig.Outbounds
		r.Lists = rawConfig.Lists
		r.WebUI = rawConfig.WebUI
		r.Lines = rawConfig.Lines

		if r.updateHandler != nil {
			r.updateHandler()
		}
		r.logger.Info().Str("duration", time.Now().Sub(startTime).String()).Msg("Config reloaded successfully")
	}
}

func loadContent(root *_Root, filePath string) error {
	fileContent, err := os.ReadFile(filePath)
	if err != nil {
		return err
	}
	err = json.Unmarshal(fileContent, root)
	if err != nil {
		return err
	}
	return nil
}

func LoadConfigFromFile(ctx context.Context, filePath string, watch bool, logger *log.Logger) (*Root, error) {
	filePath, err := filepath.Abs(filePath)
	if err != nil {
		return nil, err
	}
	var rawConfig _Root
	source, err := os.ReadFile(filePath)
	if err == nil {
		err = json.Unmarshal(source, &rawConfig)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			logger.Warn().Msg("Config file does not exist, generating a new one...")
			rawConfig = defaultRoot()
			var file *os.File
			if dir := filepath.Dir(filePath); dir != "." {
				if err = os.MkdirAll(dir, 0755); err != nil {
					return nil, common.Cause("create config directory: ", err)
				}
			}
			file, err = os.OpenFile(filePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if err != nil {
				return nil, common.Cause("create config file: ", err)
			}
			defer file.Close()
			encoder := json.NewEncoder(file)
			encoder.SetEscapeHTML(false)
			encoder.SetIndent("", "    ")
			err = encoder.Encode(&rawConfig)
			if err != nil {
				return nil, common.Cause("generate config: ", err)
			}
			source, err = os.ReadFile(filePath)
			if err != nil {
				return nil, err
			}
		} else {
			return nil, common.Cause("load config: ", err)
		}
	}
	if err = rawConfig.validate(); err != nil {
		return nil, common.Cause("validate config: ", err)
	}
	root := &Root{
		Log:       rawConfig.Log,
		Services:  rawConfig.Services,
		Router:    rawConfig.Router,
		Outbounds: rawConfig.Outbounds,
		Lists:     rawConfig.Lists,
		WebUI:     rawConfig.WebUI,
		Lines:     rawConfig.Lines,
		source:    source,
		ctx:       ctx,
		logger:    logger,
		filePath:  filePath,
	}

	if watch {
		if err := root.Watch(nil); err != nil {
			return nil, err
		}
	}
	return root, nil
}

func (r *Root) Watch(handler func() error) error {
	if r.watcher != nil {
		return errors.New("config watcher already started")
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return err
	}
	// Editors and the panel replace files atomically. Watch the directory
	// so replacement does not detach subsequent reloads.
	if err = w.Add(filepath.Dir(r.filePath)); err != nil {
		w.Close()
		return err
	}
	r.watcher = w
	r.reloadHandler = handler
	r.reloadChan = make(chan struct{}, 1)
	go r.reloadEventLoop()
	return nil
}

func defaultRoot() _Root {
	return _Root{
		Log: Log{
			Level: log.DebugLevel,
		},
		Services: []*Service{
			{
				Name:   "Hypixel-in",
				Listen: 25565,
			},
		},
		Router: Router{
			Rules: []*Rule{
				{
					Type:  RuleTypeAlways,
					Sniff: jsonx.Listable[string]{"minecraft"},
				},
				{
					Type:      RuleTypeServiceName,
					Parameter: json.RawMessage("\"Hypixel-in\""),
					Rewrite: RuleRewrite{
						Minecraft: &ruleRewriteMinecraft{
							Hostname: "mc.hypixel.net",
							Port:     25565,
						},
					},
					Outbound: "Hypixel-out",
				},
			},
			DefaultOutbound: "RESET",
		},
		Outbounds: []*Outbound{
			{
				Name:          "Hypixel-out",
				TargetAddress: "mc.hypixel.net",
				TargetPort:    25565,
				Minecraft: &MinecraftService{
					OnlineCount: onlineCount{
						Max:    20,
						Online: -1,
					},
					MotdFavicon:     "{DEFAULT_MOTD}",
					MotdDescription: "§d{NAME}§e, provided by §a§o{INFO}§r\n§c§lProxy for §6§n{HOST}:{PORT}§r",
				},
			},
		},
		Lists: map[string]set.StringSet{},
	}
}

func (r *Root) IsPreset() bool {
	if r.Lines != nil || len(r.Services) != 1 || r.Services[0] == nil ||
		len(r.Outbounds) != 1 || r.Outbounds[0] == nil || r.Outbounds[0].Minecraft == nil {
		return false
	}
	factory := defaultRoot()
	factory.Services[0].Listen = r.Services[0].Listen
	// Some installations clear both MOTD fields to pass through upstream
	// status. Only accept that exact variant, leaving custom routing intact.
	if mc := r.Outbounds[0].Minecraft; mc.MotdFavicon == "" && mc.MotdDescription == "" {
		factory.Outbounds[0].Minecraft.MotdFavicon = ""
		factory.Outbounds[0].Minecraft.MotdDescription = ""
	}
	return reflect.DeepEqual(r.Services, factory.Services) && reflect.DeepEqual(r.Outbounds, factory.Outbounds) && reflect.DeepEqual(r.Router, factory.Router)
}

func (r *Root) ReadCandidate(force bool) (*Root, error) {
	data, err := os.ReadFile(r.filePath)
	if err != nil {
		return nil, err
	}
	if !force && bytes.Equal(data, r.source) {
		return nil, nil
	}
	return r.parse(data)
}

func (r *Root) parse(data []byte) (*Root, error) {
	var raw _Root
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if err := raw.validate(); err != nil {
		return nil, err
	}
	return &Root{Log: raw.Log, Services: raw.Services, Outbounds: raw.Outbounds, Router: raw.Router, WebUI: raw.WebUI, Lists: raw.Lists, Lines: raw.Lines, source: data, filePath: r.filePath}, nil
}

func (r *Root) Adopt(next *Root) {
	r.Log, r.Services, r.Outbounds, r.Router, r.WebUI, r.Lists, r.Lines, r.source = next.Log, next.Services, next.Outbounds, next.Router, next.WebUI, next.Lists, next.Lines, next.source
}

func (r *Root) WithLines(plan lines.Plan) (*Root, error) {
	if len(r.source) == 0 {
		return nil, errors.New("当前配置没有可写文件")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(r.source, &raw); err != nil {
		return nil, err
	}
	preset := r.IsPreset()
	for key := range raw {
		switch strings.ToLower(key) {
		case "lines":
			delete(raw, key)
		case "services", "outbounds", "router":
			if preset {
				delete(raw, key)
			}
		}
	}
	value, err := json.Marshal(plan)
	if err != nil {
		return nil, err
	}
	raw["Lines"] = value
	data, err := json.MarshalIndent(raw, "", "    ")
	if err != nil {
		return nil, err
	}
	return r.parse(append(data, '\n'))
}

// Save only after all listeners and dialers have been prepared. An external
// file edit wins over a stale panel draft. Retain a private pre-edit backup.
func (r *Root) Save(next *Root) error {
	path := r.filePath
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("请使用普通文件保存配置")
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(current, r.source) {
		return fmt.Errorf("磁盘配置已有变化，请重新载入后保存")
	}
	if err = writeAtomic(path+".bak", current); err != nil {
		return err
	}
	return writeAtomic(path, next.source)
}

func writeAtomic(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".paperproxy-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
