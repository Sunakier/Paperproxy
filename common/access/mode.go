package access

const (
	DefaultMode = ""
	AllowMode   = "allow"
	BlockMode   = "block"

	// MatchAny treats the configured lists as a union. This preserves the
	// behaviour of the original ListTags implementation.
	MatchAny = "any"
	// MatchAll treats the configured lists as an intersection.
	MatchAll = "all"
)
