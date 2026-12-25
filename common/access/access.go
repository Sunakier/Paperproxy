package access

import (
	"errors"
	"strings"

	"github.com/layou233/zbproxy/v3/common/set"
)

var ErrRejected = errors.New("interrupted by access control")

// Check checks if item passes the access control.
func Check(lists []set.StringSet, mode string, item string) (hit bool) {
	return CheckWithOptions(lists, mode, item, false, MatchAny)
}

// CheckWithOptions checks an item against one or more named access lists.
// Lists are combined with an "any" match by default. The "all" match is
// useful for layered allowlists, where an item must occur in every list.
// lowerCase normalizes both the request and list entries, so configuration
// files do not need to duplicate names in lowercase.
func CheckWithOptions(lists []set.StringSet, mode string, item string, lowerCase bool, match string) (hit bool) {
	if mode == DefaultMode {
		return true
	}
	if match == "" {
		match = MatchAny
	}
	if match != MatchAny && match != MatchAll {
		panic("bad access match mode")
	}

	if lowerCase {
		item = strings.ToLower(strings.TrimSpace(item))
	}
	if match == MatchAll {
		hit = len(lists) > 0
		for _, list := range lists {
			if !contains(list, item, lowerCase) {
				return applyMode(false, mode)
			}
		}
		return applyMode(hit, mode)
	}

	for _, list := range lists {
		if contains(list, item, lowerCase) {
			return applyMode(true, mode)
		}
	}
	return applyMode(false, mode)
}

func contains(list set.StringSet, item string, lowerCase bool) bool {
	if !lowerCase {
		return list.Has(item)
	}
	if list.Has(item) {
		return true
	}
	for candidate := range list {
		if strings.ToLower(strings.TrimSpace(candidate)) == item {
			return true
		}
	}
	return false
}

func applyMode(hit bool, mode string) bool {
	switch mode {
	case AllowMode:
		if !hit {
			return false
		}
		return true
	case BlockMode:
		if hit {
			return false
		}
		return true
	}
	panic("bad access mode")
}

// ValidateMode verifies an access mode and list match mode before a service is
// started. Keeping this validation in the access package lets all config
// consumers use the same accepted values.
func ValidateMode(mode string) error {
	switch mode {
	case DefaultMode, AllowMode, BlockMode:
		return nil
	default:
		return errors.New("unknown access mode: " + mode)
	}
}

func ValidateMatch(match string) error {
	switch match {
	case "", MatchAny, MatchAll:
		return nil
	default:
		return errors.New("unknown access match mode: " + match)
	}
}
