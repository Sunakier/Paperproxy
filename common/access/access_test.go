package access

import (
	"testing"

	"github.com/layou233/zbproxy/v3/common/set"
)

func TestCheckWithOptions(t *testing.T) {
	lists := []set.StringSet{
		set.NewStringSetFromSlice([]string{"Alice", "staff"}),
		set.NewStringSetFromSlice([]string{"Bob", "staff"}),
	}

	tests := []struct {
		name      string
		mode      string
		item      string
		lowerCase bool
		match     string
		want      bool
	}{
		{name: "any allow", mode: AllowMode, item: "Alice", match: MatchAny, want: true},
		{name: "any allow miss", mode: AllowMode, item: "Eve", match: MatchAny, want: false},
		{name: "all allow", mode: AllowMode, item: "staff", match: MatchAll, want: true},
		{name: "all allow miss", mode: AllowMode, item: "Alice", match: MatchAll, want: false},
		{name: "case insensitive", mode: AllowMode, item: "  ALICE ", lowerCase: true, match: MatchAny, want: true},
		{name: "block any", mode: BlockMode, item: "Bob", match: MatchAny, want: false},
		{name: "default mode", mode: DefaultMode, item: "Eve", match: MatchAny, want: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := CheckWithOptions(lists, test.mode, test.item, test.lowerCase, test.match); got != test.want {
				t.Fatalf("CheckWithOptions() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestValidateAccessOptions(t *testing.T) {
	if err := ValidateMode("invalid"); err == nil {
		t.Fatal("ValidateMode accepted an invalid mode")
	}
	if err := ValidateMatch("invalid"); err == nil {
		t.Fatal("ValidateMatch accepted an invalid match mode")
	}
}
