package supervision

import "github.com/nwverse/persona/server/internal/domainkit/fail"

// Fail is every failure supervision returns. The zero Fail is nil; no operation returns it as a failure.
type Fail interface {
	fail.Fail
	supervisionFail()
}

type invalid struct{ fail.Invalids }

func (invalid) supervisionFail() {}

func newInvalids(code, part string) fail.Invalids {
	return fail.NewInvalids(fail.NewInvalid(fail.NewCode(code), fail.NewPart(part)))
}
