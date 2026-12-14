// Package usagelimit reads the usage-limit wait recorded on a decorated session.
//
//persona:layer library
package usagelimit

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// ResumeGrace is how long past reset a wait remains active while work resumes.
const ResumeGrace = 10 * time.Minute

func Reset(sess proto.Session) (time.Time, bool) {
	if sess.TurnErrorKind != proto.TurnErrorUsageLimit || sess.TurnErrorResetsAt == nil || sess.TurnError == "" {
		return time.Time{}, false
	}
	return *sess.TurnErrorResetsAt, true
}

func Waiting(sess proto.Session, now time.Time) bool {
	reset, ok := Reset(sess)
	return ok && now.Before(reset.Add(ResumeGrace))
}

func RefusedWithoutWork(sess proto.Session) bool {
	return sess.TurnErrorKind == proto.TurnErrorUsageLimit && sess.TurnError != "" &&
		!sess.TurnErrorAfterWork && !sess.TurnErrorResumes
}

func TakenUp(sess proto.Session, now time.Time) bool {
	if sess.TurnError != "" && sess.TurnErrorKind == proto.TurnErrorUsageLimit && sess.TurnErrorResumes {
		reset, ok := Reset(sess)
		return !ok || now.Before(reset.Add(ResumeGrace)) // its CLI goes on, whenever the reset is
	}
	if !Waiting(sess, now) {
		return false
	}
	w := sess.Work
	return w != nil && w.ResetsAt != nil && (w.WakeAt != nil || w.InteractionID != "")
}

func LookAgain(sess proto.Session, now time.Time) time.Time {
	if reset, ok := Reset(sess); ok {
		return reset.Add(ResumeGrace)
	}
	return now.Add(5*time.Hour + ResumeGrace)
}
