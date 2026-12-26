// Package lines owns the single-process port, destination and proxy selection model.
package lines

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/layou233/zbproxy/v3/common/network"
)

type Plan struct {
	Entries  []Entry  `json:"entries"`
	Egresses []Egress `json:"egresses"`
}

type Entry struct {
	Name      string     `json:"name"`
	Listen    uint16     `json:"listen"`
	Protocol  string     `json:"protocol"`
	Strategy  string     `json:"strategy"`
	UsersOnly bool       `json:"usersOnly,omitempty"`
	Upstreams []Upstream `json:"upstreams"`
}

type Upstream struct {
	Host   string `json:"host"`
	Port   uint16 `json:"port"`
	IP     string `json:"ip,omitempty"`
	Egress string `json:"egress,omitempty"`
}

type Egress struct {
	Name          string `json:"name"`
	Type          string `json:"type"`
	Address       string `json:"address"`
	Method        string `json:"method,omitempty"`
	Username      string `json:"username,omitempty"`
	Password      string `json:"password,omitempty"`
	HasPassword   bool   `json:"hasPassword,omitempty"`
	ClearPassword bool   `json:"clearPassword,omitempty"`
}

func (e Egress) options() network.ProxyOptions {
	return network.ProxyOptions{Type: e.Type, Address: e.Address, Network: "tcp", Method: e.Method, Username: e.Username, Password: e.Password}
}

// Never put a stored credential into the management response.
func (p Plan) Redacted() Plan {
	p.Entries = append([]Entry{}, p.Entries...)
	for i := range p.Entries {
		p.Entries[i].Upstreams = append([]Upstream{}, p.Entries[i].Upstreams...)
	}
	p.Egresses = append([]Egress{}, p.Egresses...)
	for i := range p.Egresses {
		e := &p.Egresses[i]
		e.HasPassword = e.Password != ""
		e.Password = ""
	}
	return p
}

func (p Plan) RestorePasswords(previous Plan) {
	for i := range p.Egresses {
		e := &p.Egresses[i]
		if e.Password == "" && !e.ClearPassword {
			for _, old := range previous.Egresses {
				if e.Name == old.Name && e.Type == old.Type && e.Address == old.Address {
					e.Password = old.Password
				}
			}
		}
		e.HasPassword, e.ClearPassword = false, false
	}
}

func validName(name string) bool {
	return name != "" && len(name) <= 96 && name == strings.TrimSpace(name) && !strings.ContainsAny(name, "\x00\n\r\t") && !strings.HasPrefix(name, "list:")
}

func (p Plan) Validate() error {
	if len(p.Entries) > 64 || len(p.Egresses) > 128 {
		return errors.New("最多支持 64 个入口和 128 个出口")
	}
	proxies := make(map[string]bool)
	for _, e := range p.Egresses {
		if !validName(e.Name) || proxies[e.Name] {
			return fmt.Errorf("出口名称无效或重复 %q", e.Name)
		}
		switch e.Type {
		case "ss", "socks5", "socks4", "socks4a":
		default:
			return fmt.Errorf("出口 %s 的代理类型无效", e.Name)
		}
		if err := network.ValidateProxyOptions(e.options()); err != nil {
			return fmt.Errorf("出口 %s: %w", e.Name, err)
		}
		proxies[e.Name] = true
	}
	names, ports := map[string]bool{}, map[uint16]bool{}
	for _, e := range p.Entries {
		if !validName(e.Name) || names[e.Name] || e.Listen == 0 || ports[e.Listen] {
			return fmt.Errorf("入口名称或端口无效或重复 %q :%d", e.Name, e.Listen)
		}
		names[e.Name], ports[e.Listen] = true, true
		if e.Protocol != "minecraft" && e.Protocol != "tcp" || e.Protocol == "tcp" && e.UsersOnly {
			return fmt.Errorf("入口 %s 的协议或名单配置无效", e.Name)
		}
		if e.Strategy != "first" && e.Strategy != "round-robin" && e.Strategy != "fastest" {
			return fmt.Errorf("入口 %s 的策略无效", e.Name)
		}
		if len(e.Upstreams) == 0 || len(e.Upstreams) > 32 {
			return fmt.Errorf("入口 %s 需配置 1 到 32 个上游", e.Name)
		}
		for j, u := range e.Upstreams {
			if u.Port == 0 || !validHost(u.Host) {
				return fmt.Errorf("%s 上游 %d 地址无效", e.Name, j+1)
			}
			if u.Egress != "" && !proxies[u.Egress] {
				return fmt.Errorf("%s 引用了不存在的出口 %q", e.Name, u.Egress)
			}
			if u.IP != "" && u.IP != "auto" {
				a, err := netip.ParseAddr(u.IP)
				if err != nil || a.Zone() != "" || a.IsUnspecified() || a.IsMulticast() {
					return fmt.Errorf("%s 固定 IP 无效", e.Name)
				}
			}
		}
	}
	return nil
}

func validHost(s string) bool {
	if s == "" || len(s) > 253 {
		return false
	}
	if a, err := netip.ParseAddr(s); err == nil {
		return a.Zone() == "" && !a.IsUnspecified() && !a.IsMulticast()
	}
	for _, label := range strings.Split(strings.TrimSuffix(s, "."), ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return false
			}
		}
	}
	return true
}

func (u Upstream) address(ip string) string {
	if ip == "" {
		ip = u.Host
	}
	return net.JoinHostPort(ip, strconv.Itoa(int(u.Port)))
}

var ErrStale = errors.New("配置已变化，请刷新后重新编辑")

type Listener struct {
	Name   string `json:"name"`
	Listen uint16 `json:"listen"`
}
type View struct {
	Plan
	Revision  string     `json:"revision"`
	Preset    bool       `json:"preset"`
	Results   []Result   `json:"results"`
	Unmanaged []Listener `json:"unmanaged"`
}
