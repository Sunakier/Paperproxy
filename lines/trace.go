package lines

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"time"
)

type TraceReport struct {
	Method string `json:"method"`
	Target string `json:"target"`
	Scope  string `json:"scope"`
	Hops   []Hop  `json:"hops"`
}

// A SOCKS/SS stream cannot carry a hop-by-hop TTL trace past the proxy.
// Resolve and pin only an address belonging to the saved endpoint.
func (r *Runtime) Trace(ctx context.Context, req Request) (TraceReport, error) {
	out := TraceReport{Method: TraceMethod()}
	_, p, err := r.lookup(req)
	if err != nil {
		return out, err
	}
	select {
	case r.diagnostic <- struct{}{}:
		defer func() { <-r.diagnostic }()
	default:
		return out, errors.New("已有 MTR 任务运行中")
	}
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	host, port, ip := p.target.Host, p.target.Port, req.IP
	out.Scope = "target"
	if p.target.Egress != "" {
		peer, portText, err := net.SplitHostPort(p.proxy.Address)
		if err != nil {
			return out, err
		}
		n, err := strconv.ParseUint(portText, 10, 16)
		if err != nil || n == 0 {
			return out, errors.New("代理端口无效")
		}
		host, port, ip = peer, uint16(n), ""
		out.Scope = "proxy"
	} else if p.target.IP != "" && p.target.IP != "auto" && (ip == "" || ip == p.target.IP) {
		host = p.target.IP
	}
	ips, err := resolve(ctx, host)
	if err != nil {
		return out, err
	}
	addr := netip.MustParseAddr(ips[0])
	if ip != "" {
		chosen, err := netip.ParseAddr(ip)
		if err != nil {
			return out, err
		}
		found := false
		for _, v := range ips {
			if chosen.Unmap().String() == v {
				found = true
			}
		}
		if !found {
			return out, errors.New("请重新解析并选择当前上游 IP")
		}
		addr = chosen.Unmap()
	}
	if !addr.IsGlobalUnicast() || addr.IsPrivate() || addr.IsLoopback() {
		return out, errors.New("MTR 仅支持公网接入点。本地代理请使用业务测速")
	}
	out.Target = netip.AddrPortFrom(addr, port).String()
	out.Hops, err = trace(ctx, addr, port)
	return out, err
}
