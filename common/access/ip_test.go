package access

import (
	"testing"

	"github.com/layou233/zbproxy/v3/common/set"
)

func TestIPListMatchersSupportCIDR(t *testing.T) {
	matchers, err := BuildIPListMatchers([]set.StringSet{
		set.NewStringSetFromSlice([]string{"203.0.113.10", "198.51.100.0/24", "2001:db8::/32"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !CheckIP(matchers, AllowMode, "198.51.100.42", MatchAny) {
		t.Fatal("CIDR address was not allowed")
	}
	if CheckIP(matchers, AllowMode, "192.0.2.1", MatchAny) {
		t.Fatal("address outside CIDR was allowed")
	}
	if CheckIP(matchers, BlockMode, "203.0.113.10", MatchAny) {
		t.Fatal("exact address was allowed")
	}
}

func TestIPPolicyValidationRequiresGeoIPDatabase(t *testing.T) {
	err := ValidateIPPolicy(IPPolicy{Mode: AllowMode, AllowCountries: []string{"CN"}})
	if err == nil {
		t.Fatal("country policy without database was accepted")
	}
}

func TestIPPolicyMatcherAllowAndBlock(t *testing.T) {
	allow, err := NewIPPolicyMatcher(IPPolicy{Mode: AllowMode, Allow: []string{"203.0.113.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	if !allow.Allow("203.0.113.7") || allow.Allow("198.51.100.7") {
		t.Fatal("unexpected allow policy result")
	}
	block, err := NewIPPolicyMatcher(IPPolicy{Mode: BlockMode, Block: []string{"198.51.100.0/24"}})
	if err != nil {
		t.Fatal(err)
	}
	if block.Allow("198.51.100.7") || !block.Allow("203.0.113.7") {
		t.Fatal("unexpected block policy result")
	}
}
