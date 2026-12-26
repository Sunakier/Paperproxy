package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"

	"github.com/layou233/zbproxy/v3"
	"github.com/layou233/zbproxy/v3/common"
	"github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/console"
	"github.com/layou233/zbproxy/v3/common/console/color"
	"github.com/layou233/zbproxy/v3/version"
	"github.com/layou233/zbproxy/v3/webui"
)

func main() {
	configPath := os.Getenv("ZBPROXY_CONFIG")
	if configPath == "" {
		configPath = "ZBProxy.json"
	}
	listenPort := 0
	if rawPort := os.Getenv("ZBPROXY_LISTEN_PORT"); rawPort != "" {
		parsedPort, parseErr := strconv.Atoi(rawPort)
		if parseErr != nil || parsedPort < 1 || parsedPort > 65535 {
			panic("invalid ZBPROXY_LISTEN_PORT")
		}
		listenPort = parsedPort
	}
	flag.StringVar(&configPath, "config", configPath, "path to the ZBProxy JSON configuration")
	flag.IntVar(&listenPort, "listen-port", listenPort, "override the listen port of a single legacy service")
	flag.Parse()
	if listenPort < 0 || listenPort > 65535 {
		panic("invalid -listen-port")
	}

	console.SetTitle(fmt.Sprintf("ZBProxy %v | Running...", version.Version))
	fmt.Println(color.Apply(color.FgHiRed, ` ______  _____   _____   _____    _____  __    __ __    __
|___  / |  _  \ |  _  \ |  _  \  /  _  \ \ \  / / \ \  / /
   / /  | |_| | | |_| | | |_| |  | | | |  \ \/ /   \ \/ /`), color.Apply(color.FgHiWhite, `
  / /   |  _  { |  ___/ |  _  /  | | | |   }  {     \  /
 / /__  | |_| | | |     | | \ \  | |_| |  / /\ \    / /
/_____| |_____/ |_|     |_|  \_\ \_____/ /_/  \_\  /_/`))
	fmt.Printf(color.Apply(color.FgHiGreen, "Welcome to ZBProxy %s (%s)!\n"), version.Version, version.CommitHash)
	fmt.Printf(color.Apply(color.FgHiBlack, "Build Information: %s, %s/%s, CGO %s\n"),
		runtime.Version(), runtime.GOOS, runtime.GOARCH, common.CGOHint)
	// go version.CheckUpdate()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	instance, err := zbproxy.NewInstance(ctx, zbproxy.Options{
		ConfigFilePath:     configPath,
		DisableReload:      false,
		ListenPortOverride: uint16(listenPort),
	})
	if err != nil {
		panic(err)
	}

	var panel *webui.Server
	var userStore *webui.UserStore
	var policy access.IPPolicy
	var policyPath string
	webConfig := instance.Config().WebUI
	if token := os.Getenv("ZBPROXY_WEB_TOKEN"); token != "" {
		webConfig.Enabled = true
		webConfig.Token = token
		if err = webConfig.Validate(); err != nil {
			panic(err)
		}
	}
	if webConfig.Enabled {
		dataDir := webConfig.EffectiveDataDir()
		policyPath = filepath.Join(dataDir, "ip-policy.json")
		policy = webConfig.IPPolicy
		if savedPolicy, exists, loadErr := webui.LoadIPPolicy(policyPath); loadErr != nil {
			panic(loadErr)
		} else if exists {
			policy = savedPolicy
		} else if err = webui.SaveIPPolicy(policyPath, policy); err != nil {
			panic(err)
		}
		if err = instance.ApplyIPPolicy(policy); err != nil {
			panic(err)
		}
		userStore, err = webui.LoadUserStore(filepath.Join(dataDir, "users.json"))
		if err != nil {
			panic(err)
		}
		_, userErr := os.Stat(filepath.Join(dataDir, "users.json"))
		if configuredUsers := instance.Config().Lists["users"]; configuredUsers != nil && errors.Is(userErr, os.ErrNotExist) {
			configuredNames := make([]string, 0, len(configuredUsers))
			for name := range configuredUsers {
				configuredNames = append(configuredNames, name)
			}
			if err = userStore.MergeNames(configuredNames); err != nil {
				panic(err)
			}
		}
		managedNames := userStore.EnabledNames()
		managedUUIDs := make([]string, 0)
		for _, user := range userStore.List() {
			if user.Enabled {
				managedUUIDs = append(managedUUIDs, user.UUID)
			}
		}
		if err = instance.ApplyManagedUserData(managedNames, managedUUIDs); err != nil {
			panic(err)
		}
		if err = instance.Stats().SetRecordPath(filepath.Join(dataDir, "traffic.jsonl")); err != nil {
			panic(err)
		}
	}

	err = instance.Start()
	if err != nil {
		panic(err)
	}
	if webConfig.Enabled {
		panel, err = webui.NewServer(webui.ServerConfig{
			Listen:        webConfig.EffectiveListen(),
			Token:         webConfig.Token,
			Reload:        instance.Reload,
			Lines:         instance,
			ApplyUUIDs:    instance.ApplyManagedUserUUIDs,
			ApplyUserData: instance.ApplyManagedUserData,
			IPPolicy:      policy,
			IPPolicyPath:  policyPath,
			PolicyStore:   instance.PolicyStore(),
		}, userStore, instance.Stats(), instance.ApplyManagedUsers)
		if err != nil {
			panic(err)
		}
		go func() {
			if serveErr := panel.Start(); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) && !errors.Is(serveErr, os.ErrClosed) {
				fmt.Printf("WebUI stopped: %v\n", serveErr)
			}
		}()
		fmt.Printf("WebUI listening on %s\n", webConfig.EffectiveListen())
	}

	signalChan := make(chan os.Signal, 1)
	signal.Notify(signalChan, syscall.SIGHUP, syscall.SIGTERM, os.Interrupt)
	for {
		select {
		case s := <-signalChan:
			switch s {
			case syscall.SIGHUP:
				instance.Reload()
			case syscall.SIGTERM, os.Interrupt:
				cancel()
				if panel != nil {
					_ = panel.Close()
				}
				instance.Close()
				return
			}
		}
	}
}
