package access

import (
	"errors"
	"net/netip"
	"os"
	"strings"
	"sync"
)

// PolicyStore is shared by all listeners of one instance. Its zero value has
// no dynamic restrictions. Only the owner of the store should close it.
type PolicyStore struct {
	writer  sync.Mutex
	mu      sync.RWMutex
	current *IPPolicyMatcher
	closed  bool
}

// Apply prepares the matcher and persists the candidate before publication.
// Old lookups keep working during disk I/O. The callback must not call Apply
// or Close on this same store.
func (s *PolicyStore) Apply(policy IPPolicy, persist func() error) error {
	return s.apply(policy, persist, false)
}

// Load permits recovery from a missing file at startup. Dependent rules
// fail closed. A replacement must always pass the full validation.
func (s *PolicyStore) Load(policy IPPolicy) error {
	return s.apply(policy, nil, true)
}

func (s *PolicyStore) apply(policy IPPolicy, persist func() error, initial bool) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	if s.closed {
		return os.ErrClosed
	}
	next, err := newIPPolicyMatcher(policy, initial && s.current == nil)
	if err != nil {
		return err
	}
	if persist != nil {
		if err := persist(); err != nil {
			_ = next.Close()
			return err
		}
	}
	s.mu.Lock()
	previous := s.current
	s.current = next
	s.mu.Unlock()
	// Acquiring the write lock already waited for every old reader.
	_ = previous.Close()
	return nil
}

func (s *PolicyStore) Allow(ip string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return !s.closed && s.current.Allow(ip)
}

func (s *PolicyStore) Lookup(ip string) (GeoInfo, error) {
	address, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil || address.Zone() != "" {
		return GeoInfo{}, errors.New("请输入单个 IPv4 或 IPv6 地址")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed {
		return GeoInfo{}, os.ErrClosed
	}
	return s.current.lookup(address.Unmap())
}

func (s *PolicyStore) Info() DatabaseInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.current == nil {
		return DatabaseInfo{}
	}
	return s.current.database
}

func (s *PolicyStore) Close() error {
	s.writer.Lock()
	defer s.writer.Unlock()
	s.mu.Lock()
	previous := s.current
	s.current = nil
	s.closed = true
	s.mu.Unlock()
	return previous.Close()
}
