package rolecap

import "github.com/nwverse/persona/server/internal/domainkit/fail"

// Fail is every failure rolecap returns. The zero Fail is nil; no operation returns it as a failure.
type Fail interface {
	fail.Fail
	rolecapFail()
}

type invalid struct{ fail.Invalid }

func (invalid) rolecapFail() {}

func invalidInput(code, part string) Fail {
	return invalid{fail.NewInvalid(fail.NewCode(code), fail.NewPart(part))}
}

type escalation struct{ fail.Refusal }

func (escalation) rolecapFail() {}

func escalationIn(part string) Fail {
	return escalation{fail.NewRefusal(fail.NewCode("rolecap.escalation." + part))}
}
