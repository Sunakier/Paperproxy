package lines

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/layou233/zbproxy/v3/common/network"
)

const (
	probeTimeout    = 5 * time.Second
	refreshInterval = 60 * time.Second
	maxIPs          = 12
)

type Result struct {
	ProxyOnly bool      `json:"proxyOnly,omitempty"`
	Entry     string    `json:"entry"`
	Index     int       `json:"index"`
	IP        string    `json:"ip"`
	Egress    string    `json:"egress"`
	DialMS    float64   `json:"dialMs"`
	StatusMS  float64   `json:"statusMs"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checkedAt"`
	Selected  bool      `json:"selected"`
}

type Runtime struct {
	pools      map[string]*pool
	slots      chan struct{}
	diagnostic chan struct{}
}

type pool struct {
	entry  Entry
	routes []*path
	next   atomic.Uint64
	mu     sync.RWMutex
}

type path struct {
	target  Upstream
	dialer  network.Dialer
	proxy   Egress
	probing atomic.Bool
	results []Result // protected by pool.mu
	cache   statusCache
}

// Choice is fixed before dialing, including the logical host used by the MC handshake.
type Choice struct {
	Host            string
	Port            uint16
	Address, Egress string
	Dialer          network.Dialer
	cache           *statusCache
}

func New(p Plan) (*Runtime, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	r := &Runtime{pools: make(map[string]*pool), slots: make(chan struct{}, 6), diagnostic: make(chan struct{}, 1)}
	dialers := map[string]network.Dialer{"": network.SystemDialer}
	proxies := map[string]Egress{}
	for _, e := range p.Egresses {
		d, err := network.NewProxyDialer(network.SystemDialer, e.options())
		if err != nil {
			return nil, fmt.Errorf("出口 %s: %w", e.Name, err)
		}
		dialers[e.Name], proxies[e.Name] = d, e
	}
	for _, e := range p.Entries {
		g := &pool{entry: e}
		for _, u := range e.Upstreams {
			g.routes = append(g.routes, &path{target: u, dialer: dialers[u.Egress], proxy: proxies[u.Egress]})
		}
		r.pools[e.Name] = g
	}
	return r, nil
}

// Pick the best valid IP per upstream first. A manual DNS comparison must
// never implicitly change an explicit IP or a proxy-resolved hostname.
func (p *path) best(now time.Time) (string, float64) {
	ip := p.target.IP
	auto := ip == "auto"
	if auto {
		ip = ""
	}
	best := float64(0)
	for _, v := range p.results {
		if v.ProxyOnly || v.Error != "" || now.Sub(v.CheckedAt) > 3*refreshInterval || !auto && ip != v.IP || auto && v.IP == "" {
			continue
		}
		if best == 0 || v.StatusMS < best {
			best, ip = v.StatusMS, v.IP
		}
	}
	return ip, best
}

func (g *pool) pick(advance bool) (int, string) {
	now := time.Now()
	idx := 0
	switch g.entry.Strategy {
	case "round-robin":
		n := g.next.Load()
		if advance {
			n = g.next.Add(1) - 1
		}
		idx = int(n % uint64(len(g.routes)))
	case "fastest":
		var best float64
		for i, p := range g.routes {
			_, elapsed := p.best(now)
			if elapsed > 0 && (best == 0 || elapsed < best) {
				idx, best = i, elapsed
			}
		}
	}
	ip, _ := g.routes[idx].best(now)
	return idx, ip
}

func (r *Runtime) Choose(entry string, advance bool) *Choice {
	if r == nil {
		return nil
	}
	g := r.pools[entry]
	if g == nil {
		return nil
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	i, ip := g.pick(advance)
	p := g.routes[i]
	return &Choice{Host: p.target.Host, Port: p.target.Port, Address: p.target.address(ip), Egress: p.target.Egress, Dialer: p.dialer, cache: &p.cache}
}

func (r *Runtime) Results() []Result {
	list := []Result{}
	for _, g := range r.pools {
		g.mu.RLock()
		current, ip := g.pick(false)
		for i, p := range g.routes {
			for _, v := range p.results {
				v.Selected = !v.ProxyOnly && i == current && ip == v.IP && v.Error == "" && time.Since(v.CheckedAt) <= 3*refreshInterval
				list = append(list, v)
			}
		}
		g.mu.RUnlock()
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].Entry < list[j].Entry })
	return list
}

// Only opt-in automatic selection schedules traffic. No probe is in the
// critical path of a player's login; a cold pool uses its configured order.
func (r *Runtime) Run(ctx context.Context) {
	var jobs []Request
	for _, g := range r.pools {
		for i, p := range g.routes {
			if g.entry.Strategy == "fastest" || p.target.IP == "auto" {
				jobs = append(jobs, Request{Entry: g.entry.Name, Index: i})
			}
		}
	}
	// Fixed workers also bound concurrent DNS requests. Candidate dials share
	// the global semaphore with interactive checks.
	for worker := 0; worker < min(4, len(jobs)); worker++ {
		go func(offset int) {
			for ctx.Err() == nil {
				for n := offset; n < len(jobs); n += 4 {
					if ctx.Err() != nil {
						return
					}
					_, _ = r.Probe(ctx, jobs[n], false)
				}
				timer := time.NewTimer(refreshInterval)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}(worker)
	}
}

type Request struct {
	Entry string `json:"entry"`
	Index int    `json:"index"`
	IP    string `json:"ip,omitempty"`
}

func (r *Runtime) lookup(req Request) (*pool, *path, error) {
	g := r.pools[req.Entry]
	if g == nil || req.Index < 0 || req.Index >= len(g.routes) {
		return nil, nil, errors.New("请先保存入口及上游配置")
	}
	return g, g.routes[req.Index], nil
}

func resolve(ctx context.Context, host string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	seen := make(map[netip.Addr]bool)
	var ips []string
	for _, addr := range addrs {
		a := addr.Unmap()
		if !a.IsValid() || a.IsUnspecified() || a.IsMulticast() || a.Zone() != "" || seen[a] {
			continue
		}
		seen[a] = true
		ips = append(ips, a.String())
		if len(ips) >= maxIPs {
			break
		}
	}
	if len(ips) == 0 {
		return nil, errors.New("未找到可用的 A / AAAA 地址")
	}
	return ips, nil
}

func (r *Runtime) DNS(ctx context.Context, req Request) ([]string, error) {
	_, p, err := r.lookup(req)
	if err != nil {
		return nil, err
	}
	return resolve(ctx, p.target.Host)
}

func (p *path) candidates(ctx context.Context, manual bool) ([]string, error) {
	ip := p.target.IP
	if p.target.Host == ip {
		return []string{ip}, nil
	}
	if ip != "auto" && !manual {
		return []string{ip}, nil
	}
	ips, err := resolve(ctx, p.target.Host)
	if ip == "auto" {
		return ips, err
	}
	// A fixed IP or proxy-side resolution can work even when local DNS fails.
	for _, a := range ips {
		if a == ip {
			return ips, nil
		}
	}
	return append([]string{ip}, ips...), nil
}

func (r *Runtime) Probe(ctx context.Context, req Request, manual bool) ([]Result, error) {
	g, p, err := r.lookup(req)
	if err != nil {
		return nil, err
	}
	if !p.probing.CompareAndSwap(false, true) {
		return nil, errors.New("该上游正在测速，请稍后刷新")
	}
	defer p.probing.Store(false)
	var ips []string
	var resolveErr error
	if g.entry.Protocol == "tcp" && p.proxy.Type == "ss" {
		// A write-only SS setup provides no per-IP signal. Avoid opening identical
		// tunnels for every DNS answer or advertising a false fastest target.
		ip := p.target.IP
		if ip == "auto" {
			ip = ""
		}
		ips = []string{ip}
	} else {
		ips, resolveErr = p.candidates(ctx, manual)
	}
	if resolveErr != nil {
		ips = []string{""}
	}
	if req.IP != "" {
		found := false
		for _, ip := range ips {
			if ip == req.IP {
				found = true
			}
		}
		if !found {
			return nil, errors.New("该 IP 不在此上游的候选范围内，请重新解析")
		}
		ips = []string{req.IP}
	}
	results := make([]Result, len(ips))
	var wg sync.WaitGroup
	for i, ip := range ips {
		results[i] = Result{Entry: req.Entry, Index: req.Index, IP: ip, Egress: p.target.Egress, CheckedAt: time.Now().UTC()}
		if resolveErr != nil {
			results[i].Error = resolveErr.Error()
			continue
		}
		wg.Add(1)
		go func(v *Result) {
			defer wg.Done()
			select {
			case r.slots <- struct{}{}:
				defer func() { <-r.slots }()
			case <-ctx.Done():
				return
			}
			p.measure(ctx, g.entry.Protocol, v)
		}(&results[i])
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	sort.SliceStable(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if (a.Error == "") != (b.Error == "") {
			return a.Error == ""
		}
		return a.StatusMS < b.StatusMS
	})
	g.mu.Lock()
	if req.IP != "" {
		saved := []Result{results[0]}
		for _, prior := range p.results {
			if prior.IP != req.IP && len(saved) < maxIPs+1 && time.Since(prior.CheckedAt) < 3*refreshInterval {
				saved = append(saved, prior)
			}
		}
		p.results = saved
	} else {
		p.results = append([]Result(nil), results...)
	}
	current, ip := g.pick(false)
	for i, v := range results {
		results[i].Selected = !v.ProxyOnly && current == req.Index && ip == v.IP && v.Error == ""
	}
	g.mu.Unlock()
	return results, nil
}

func (p *path) measure(ctx context.Context, protocol string, result *Result) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	start := time.Now()
	conn, err := p.dialer.DialContext(ctx, "tcp", p.target.address(result.IP))
	result.DialMS = milliseconds(time.Since(start))
	if err == nil {
		defer conn.Close()
		if protocol == "tcp" && p.proxy.Type == "ss" {
			result.ProxyOnly = true
		}
		if protocol == "minecraft" {
			_, err = queryStatus(ctx, conn, p.target.Host, p.target.Port, 767)
		}
	}
	result.CheckedAt = time.Now().UTC()
	if err != nil {
		result.Error = err.Error()
		return
	}
	result.StatusMS = milliseconds(time.Since(start))
}

func milliseconds(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
