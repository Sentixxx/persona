package evidence

// Version is a version as evidence knows it. The zero Version is an unpinned version: ParseVersion returns it for empty
// text.
type Version struct{ version string }

// ParseVersion is the version raw names; empty text is the zero Version.
func ParseVersion(raw string) Version { return Version{version: raw} }

// Wire is the version as the wire carries it. Adapters only.
func (x Version) Wire() string { return x.version }
