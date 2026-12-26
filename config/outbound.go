package config

import (
	"fmt"

	"github.com/layou233/zbproxy/v3/common/network"
)

type Outbound struct {
	Name          string `json:",omitempty"`
	Dialer        string `json:",omitempty"`
	TargetAddress string `json:",omitempty"`
	TargetPort    uint16 `json:",omitempty"`
	// RelayBufferSize is used for the fallback userspace relay path. Linux
	// zero-copy forwarding continues to use the kernel pipe path.
	RelayBufferSize      int                            `json:",omitempty"`
	Minecraft            *MinecraftService              `json:",omitempty"`
	SocketOptions        *network.OutboundSocketOptions `json:",omitempty"`
	ProxyProtocolVersion int8                           `json:",omitempty"`
	ProxyOptions         ProxyOptions                   `json:",omitempty"`
}

func (o *Outbound) Validate() error {
	if o == nil {
		return fmt.Errorf("outbound is nil")
	}
	if o.RelayBufferSize < 0 {
		return fmt.Errorf("outbound %q has a negative RelayBufferSize", o.Name)
	}
	if err := network.ValidateProxyOptions(o.ProxyOptions); err != nil {
		return fmt.Errorf("outbound %q ProxyOptions: %w", o.Name, err)
	}
	if o.Minecraft != nil {
		if err := o.Minecraft.HostnameAccess.validate(o.Name + " Minecraft.HostnameAccess"); err != nil {
			return err
		}
		if err := o.Minecraft.NameAccess.validate(o.Name + " Minecraft.NameAccess"); err != nil {
			return err
		}
		if err := o.Minecraft.UUIDAccess.validate(o.Name + " Minecraft.UUIDAccess"); err != nil {
			return err
		}
	}
	return nil
}
