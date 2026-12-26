package config

import (
	"fmt"

	accesscontrol "github.com/layou233/zbproxy/v3/common/access"
	"github.com/layou233/zbproxy/v3/common/network"
)

type Service struct {
	Name          string
	TargetAddress string `json:",omitempty"`
	TargetPort    uint16 `json:",omitempty"`
	Listen        uint16

	// RelayBufferSize controls the userspace copy buffer on platforms where
	// zero-copy is unavailable. A zero value keeps the 16 KiB default.
	RelayBufferSize int `json:",omitempty"`
	// MaxConnections limits concurrent inbound connections for this service.
	// Zero disables the limit.
	MaxConnections int `json:",omitempty"`

	EnableProxyProtocol bool                          `json:",omitempty"`
	IPAccess            access                        `json:",omitempty"`
	Minecraft           *MinecraftService             `json:",omitempty"`
	TLSSniffing         *tlsSniffing                  `json:",omitempty"`
	SocketOptions       *network.InboundSocketOptions `json:",omitempty"`
	Outbound            ProxyOptions                  `json:",omitempty"`
}

type access struct {
	Mode      string   // 'allow' or 'block' or empty
	ListTags  []string `json:",omitempty"`
	LowerCase bool     `json:",omitempty"`
	// Match controls how multiple ListTags are combined. "any" is the
	// backwards-compatible union behaviour. "all" requires every list to
	// contain the value.
	Match string `json:",omitempty"`
}

type MinecraftService struct {
	EnableHostnameRewrite bool   `json:",omitempty"`
	RewrittenHostname     string `json:",omitempty"`

	OnlineCount onlineCount

	IgnoreFMLSuffix   bool `json:",omitempty"`
	IgnoreSRVRedirect bool `json:",omitempty"`

	HostnameAccess access `json:",omitempty"`
	NameAccess     access `json:",omitempty"`
	UUIDAccess     access `json:",omitempty"`

	PingMode        string
	MotdFavicon     string
	MotdDescription string
}

func (s *Service) Validate() error {
	if s == nil {
		return fmt.Errorf("service is nil")
	}
	if s.RelayBufferSize < 0 {
		return fmt.Errorf("service %q has a negative RelayBufferSize", s.Name)
	}
	if s.MaxConnections < 0 {
		return fmt.Errorf("service %q has a negative MaxConnections", s.Name)
	}
	if err := s.IPAccess.validate(s.Name + " IPAccess"); err != nil {
		return err
	}
	if s.Outbound != (ProxyOptions{}) {
		if s.Minecraft == nil {
			return fmt.Errorf("service %q: use Outbounds[].ProxyOptions for routed services", s.Name)
		}
		if err := network.ValidateProxyOptions(s.Outbound); err != nil {
			return fmt.Errorf("service %q Outbound: %w", s.Name, err)
		}
	}
	if s.Minecraft != nil {
		if err := s.Minecraft.HostnameAccess.validate(s.Name + " Minecraft.HostnameAccess"); err != nil {
			return err
		}
		if err := s.Minecraft.NameAccess.validate(s.Name + " Minecraft.NameAccess"); err != nil {
			return err
		}
		if err := s.Minecraft.UUIDAccess.validate(s.Name + " Minecraft.UUIDAccess"); err != nil {
			return err
		}
	}
	return nil
}

func (value access) validate(name string) error {
	if err := accesscontrol.ValidateMode(value.Mode); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if err := accesscontrol.ValidateMatch(value.Match); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

type onlineCount struct {
	Max            int32
	Online         int32
	EnableMaxLimit bool
	Sample         any `json:",omitempty"`
}

type tlsSniffing struct {
	RejectNonTLS     bool
	RejectIfNonMatch bool     `json:",omitempty"`
	SNIAllowListTags []string `json:",omitempty"`
}

type ProxyOptions = network.ProxyOptions
