package access

import (
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"

	"github.com/layou233/zbproxy/v3/common/set"
	"github.com/oschwald/geoip2-golang"
)

// IPPolicy is the runtime policy managed by the WebUI. Entries in Allow and
// Block accept both individual addresses and CIDR prefixes. Country filters
// require a MaxMind country database at GeoIPDatabase.
type IPPolicy struct {
	Mode            string   `json:"mode,omitempty"`
	Match           string   `json:"match,omitempty"`
	Allow           []string `json:"allow,omitempty"`
	Block           []string `json:"block,omitempty"`
	AllowCountries  []string `json:"allowCountries,omitempty"`
	BlockCountries  []string `json:"blockCountries,omitempty"`
	GeoIPDatabase   string   `json:"geoIpDatabase,omitempty"`
	GeoIPAutoUpdate bool     `json:"geoIpAutoUpdate,omitempty"`
}

type IPListMatcher struct {
	exact    map[netip.Addr]struct{}
	prefixes []netip.Prefix
}

func BuildIPListMatchers(lists []set.StringSet) ([]IPListMatcher, error) {
	matchers := make([]IPListMatcher, 0, len(lists))
	for index, list := range lists {
		matcher := IPListMatcher{exact: make(map[netip.Addr]struct{})}
		for raw := range list {
			entry := strings.TrimSpace(raw)
			if entry == "" {
				continue
			}
			if address, err := netip.ParseAddr(entry); err == nil {
				matcher.exact[address.Unmap()] = struct{}{}
				continue
			}
			prefix, err := netip.ParsePrefix(entry)
			if err != nil {
				return nil, fmt.Errorf("invalid IP or CIDR %q in list %d: %w", entry, index, err)
			}
			matcher.prefixes = append(matcher.prefixes, prefix.Masked())
		}
		matchers = append(matchers, matcher)
	}
	return matchers, nil
}

func (m IPListMatcher) Contains(address netip.Addr) bool {
	address = address.Unmap()
	if _, ok := m.exact[address]; ok {
		return true
	}
	for _, prefix := range m.prefixes {
		if prefix.Contains(address) {
			return true
		}
	}
	return false
}

func CheckIP(lists []IPListMatcher, mode, item, match string) bool {
	address, err := netip.ParseAddr(strings.TrimSpace(item))
	if err != nil {
		return false
	}
	if mode == DefaultMode {
		return true
	}
	if match == "" {
		match = MatchAny
	}
	hit := false
	if match == MatchAll {
		hit = len(lists) > 0
		for _, list := range lists {
			if !list.Contains(address) {
				hit = false
				break
			}
		}
	} else {
		for _, list := range lists {
			if list.Contains(address) {
				hit = true
				break
			}
		}
	}
	return applyMode(hit, mode)
}

type IPPolicyMatcher struct {
	policy         IPPolicy
	allow          IPListMatcher
	block          IPListMatcher
	geo            *geoip2.Reader
	database       DatabaseInfo
	geoMu          sync.RWMutex
	allowCountries map[string]struct{}
	blockCountries map[string]struct{}
}

func ValidateIPPolicy(policy IPPolicy) error {
	if err := ValidateMode(policy.Mode); err != nil {
		return err
	}
	if err := ValidateMatch(policy.Match); err != nil {
		return err
	}
	for _, country := range append(append([]string{}, policy.AllowCountries...), policy.BlockCountries...) {
		country = strings.TrimSpace(country)
		if len(country) != 2 || country != strings.ToUpper(country) || country[0] < 'A' || country[0] > 'Z' || country[1] < 'A' || country[1] > 'Z' {
			return fmt.Errorf("invalid ISO country code %q", country)
		}
	}
	if policy.usesCountries() && strings.TrimSpace(policy.GeoIPDatabase) == "" {
		return errors.New("GeoIPDatabase is required when country filters are configured")
	}
	return nil
}

func NewIPPolicyMatcher(policy IPPolicy) (*IPPolicyMatcher, error) {
	return newIPPolicyMatcher(policy, false)
}

func newIPPolicyMatcher(policy IPPolicy, initial bool) (*IPPolicyMatcher, error) {
	if err := ValidateIPPolicy(policy); err != nil {
		return nil, err
	}
	allow, err := parsePolicyEntries(policy.Allow)
	if err != nil {
		return nil, fmt.Errorf("allow IP policy: %w", err)
	}
	block, err := parsePolicyEntries(policy.Block)
	if err != nil {
		return nil, fmt.Errorf("block IP policy: %w", err)
	}
	matcher := &IPPolicyMatcher{
		policy:         policy,
		allow:          allow,
		block:          block,
		allowCountries: make(map[string]struct{}, len(policy.AllowCountries)),
		blockCountries: make(map[string]struct{}, len(policy.BlockCountries)),
	}
	for _, country := range policy.AllowCountries {
		matcher.allowCountries[strings.ToUpper(strings.TrimSpace(country))] = struct{}{}
	}
	for _, country := range policy.BlockCountries {
		matcher.blockCountries[strings.ToUpper(strings.TrimSpace(country))] = struct{}{}
	}
	if path := strings.TrimSpace(policy.GeoIPDatabase); path != "" {
		matcher.geo, matcher.database, err = openDatabase(path)
		// On restart, leave the panel reachable for repair. A country policy
		// must never silently turn into an IP-only policy on database failure.
		if initial && err != nil {
			matcher.database.Path = path
			matcher.database.Error = err.Error()
			matcher.database.Restricted = policy.usesCountries()
			return matcher, nil
		}
		if err != nil {
			return nil, fmt.Errorf("无法加载 GeoIP 数据库: %w", err)
		}
	}
	return matcher, nil
}

func parsePolicyEntries(entries []string) (IPListMatcher, error) {
	list := make(set.StringSet, len(entries))
	for _, entry := range entries {
		list[entry] = struct{}{}
	}
	matchers, err := BuildIPListMatchers([]set.StringSet{list})
	if err != nil {
		return IPListMatcher{}, err
	}
	return matchers[0], nil
}

func (m *IPPolicyMatcher) Allow(item string) bool {
	if m == nil {
		return true
	}
	address, err := netip.ParseAddr(strings.TrimSpace(item))
	if err != nil {
		return false
	}
	address = address.Unmap()
	var country string
	// A database used only for operator lookups adds no GeoIP query to
	// connection admission.
	if m.policy.usesCountries() && !isLocal(address) {
		country = m.country(address)
	}
	allowed, _ := m.decision(address, country)
	return allowed
}

func (p IPPolicy) usesCountries() bool {
	return (p.Mode != BlockMode && len(p.AllowCountries) > 0) || len(p.BlockCountries) > 0
}

// decision is shared by connection admission and the panel's policy preview.
func (m *IPPolicyMatcher) decision(address netip.Addr, country string) (bool, string) {
	if m == nil {
		return true, "未启用动态策略"
	}
	if m.database.Restricted {
		return false, "国家规则所需数据库不可用，暂时拒绝新连接"
	}
	allowIP := m.allow.Contains(address)
	blockIP := m.block.Contains(address)
	allowCountry := country != "" && hasCountry(m.allowCountries, country)
	blockCountry := country != "" && hasCountry(m.blockCountries, country)
	allowMatch := allowIP || allowCountry
	blockMatch := blockIP || blockCountry
	if m.policy.Match == MatchAll {
		if len(m.policy.Allow) > 0 || len(m.allowCountries) > 0 {
			allowMatch = (len(m.policy.Allow) == 0 || allowIP) && (len(m.allowCountries) == 0 || allowCountry)
		}
		if len(m.policy.Block) > 0 || len(m.blockCountries) > 0 {
			blockMatch = (len(m.policy.Block) == 0 || blockIP) && (len(m.blockCountries) == 0 || blockCountry)
		}
	}
	if blockMatch {
		return false, "命中阻止条件"
	}
	// A legacy empty mode with non-empty lists still enforces those lists.
	if m.policy.Mode == AllowMode || (m.policy.Mode == DefaultMode && (len(m.policy.Allow) > 0 || len(m.allowCountries) > 0)) {
		if allowMatch {
			return true, "命中允许条件"
		}
		return false, "未命中允许条件"
	}
	if m.policy.Mode == BlockMode || len(m.policy.Block) > 0 || len(m.blockCountries) > 0 {
		return true, "未命中阻止条件"
	}
	return true, "未启用动态策略"
}

func (m *IPPolicyMatcher) country(address netip.Addr) string {
	m.geoMu.RLock()
	geo := m.geo
	if geo == nil {
		m.geoMu.RUnlock()
		return ""
	}
	record, err := geo.Country(address.AsSlice())
	m.geoMu.RUnlock()
	if err != nil {
		return ""
	}
	return strings.ToUpper(record.Country.IsoCode)
}

func hasCountry(countries map[string]struct{}, country string) bool {
	_, ok := countries[country]
	return ok
}

func (m *IPPolicyMatcher) Close() error {
	if m == nil {
		return nil
	}
	m.geoMu.Lock()
	defer m.geoMu.Unlock()
	if m.geo == nil {
		return nil
	}
	err := m.geo.Close()
	m.geo = nil
	return err
}
