package agenthighlights

import "github.com/nwverse/persona/server/internal/domainkit/fail"

// Fail is every failure agenthighlights returns. The zero Fail is nil; no constructor returns it as a failure.
type Fail interface {
	fail.Fail
	agenthighlightsFail()
}

type invalid struct{ fail.Invalid }

func (invalid) agenthighlightsFail() {}

type invalids struct{ fail.Invalids }

func (invalids) agenthighlightsFail() {}

func wrongValue(code, part string) Fail {
	return invalid{fail.NewInvalid(fail.NewCode(code), fail.NewPart(part))}
}

func appendWrong(parts []fail.Invalid, ok bool, code, part string) []fail.Invalid {
	if ok {
		return parts
	}
	return append(parts, fail.NewInvalid(fail.NewCode(code), fail.NewPart(part)))
}

func invalidParts(parts []fail.Invalid) Fail {
	if len(parts) == 1 {
		return invalid{parts[0]}
	}
	list := fail.NewInvalids(parts[0])
	for _, p := range parts[1:] {
		list = list.With(p)
	}
	return invalids{list}
}
