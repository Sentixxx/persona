package team

import "github.com/nwverse/persona/server/internal/domainkit/fail"

// Fail is every failure team returns. The zero Fail is nil; no operation returns it as a failure.
type Fail interface {
	fail.Fail
	teamFail()
}

type invalid struct{ fail.Invalid }

func (invalid) teamFail() {}
