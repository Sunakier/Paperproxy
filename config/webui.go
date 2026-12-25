package config

import (
	"errors"
	"strings"

	accesscontrol "github.com/layou233/zbproxy/v3/common/access"
)

// WebUI controls the optional local administration panel. The panel is
// disabled by default so existing deployments keep their current network
// surface.
type WebUI struct {
	Enabled  bool
	Listen   string                 `json:",omitempty"`
	Token    string                 `json:",omitempty"`
	DataDir  string                 `json:",omitempty"`
	IPPolicy accesscontrol.IPPolicy `json:",omitempty"`
}

func (w WebUI) EffectiveListen() string {
	if strings.TrimSpace(w.Listen) == "" {
		return "127.0.0.1:8080"
	}
	return strings.TrimSpace(w.Listen)
}

func (w WebUI) EffectiveDataDir() string {
	if strings.TrimSpace(w.DataDir) == "" {
		return "data"
	}
	return strings.TrimSpace(w.DataDir)
}

func (w WebUI) Validate() error {
	if !w.Enabled {
		return nil
	}
	if strings.TrimSpace(w.Token) == "" {
		return errors.New("WebUI.Token must be set when WebUI is enabled")
	}
	if len([]byte(w.Token)) < 16 {
		return errors.New("WebUI.Token must contain at least 16 bytes")
	}
	if err := accesscontrol.ValidateIPPolicy(w.IPPolicy); err != nil {
		return err
	}
	return nil
}
