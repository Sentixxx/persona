package events

import "github.com/nwverse/persona/server/internal/domainkit/fail"

// Fail is a validation failure in an event or its cause. The zero Fail is nil.
type Fail interface {
	fail.Fail
	eventsFail()
}

type invalid struct{ fail.Invalids }

func (invalid) eventsFail() {}

// wrong adds an invalid part when its rule fails.
func wrong(parts []fail.Invalid, ok bool, code, part string) []fail.Invalid {
	if ok {
		return parts
	}
	return append(parts, fail.NewInvalid(fail.NewCode(code), fail.NewPart(part)))
}

// invalidParts combines a nonempty list of invalid parts into one failure.
func invalidParts(parts []fail.Invalid) Fail {
	all := fail.NewInvalids(parts[0])
	for _, p := range parts[1:] {
		all = all.With(p)
	}
	return invalid{all}
}
