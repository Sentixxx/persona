package evidencestore

import (
	"testing"
)

func TestAcceptanceGapEvidenceBoundaries(t *testing.T) {
	for _, tc := range []struct {
		text string
		gap  bool
	}{
		{"待验证", true}, {"仍缺截图", true}, {"本地通过；仍缺截图", true}, {"现场效果待验证", true}, // i18n-ignore: agent evidence
		{"待办已全部完成", false}, // i18n-ignore: completed work is not a gap
		{"pending", true}, {"not yet", true}, {"not yet done", true}, {"CI pending", true},
		{"Local checks passed. CI pending", true}, {"No pending work remains", false}, {"No CI pending", false},
		{"All checks passed; no pending work remains", false}, {"No tests pending", false}, {"There is no verification pending", false},
		{"No pending work remains; CI pending", true},
		{"Not run", true}, {"Missing: live check", true}, {"Tests not yet run", true},
		{"Local checks passed; pending verification on device", true}, {"未验证线上效果", true}, // i18n-ignore: agent evidence
		{"The hypothesis does not hold", false}, {"The experiment was inconclusive", false},
		{"Verified the missing-field regression", false}, {"No missing evidence", false},
		// A leading negation covers only its own clause; a contrasting clause after
		// "but"/"however" can still carry an explicit gap (ARK review on 69da60a).
		{"Nothing failed but verification is pending", true},
		{"No blockers yet but CI pending", true},
		{"No tests failed however CI pending", true},
		// Copula-less completions are still completions, not pending gaps.
		{"Pending checks complete", false}, {"Pending items resolved", false}, {"Pending tests finished", false},
		// ARK review on 536e6b8: any explicit "<noun> pending" / "still pending",
		// not only the ci/checks/verification nouns.
		{"deployment pending", true}, {"screenshots pending", true},
		{"CI is still pending", true}, {"checks are still pending", true}, {"The build is still pending", true},
		// ...but negated or completed pending wording stays safe.
		{"No deployment pending", false}, {"Nothing is pending", false}, {"All reviews are complete", false},
		// Mid-sentence direct negation of the pending tail must not be generic gaps.
		{"It is not pending", false}, {"Deployment is not still pending", false},
		// The negation scope hole also applies to and/yet/while joins (ARK on 536e6b8).
		{"Nothing failed and verification is pending", true},
		{"Nothing failed while verification is pending", true},
		{"No blockers, yet CI pending", true},
		// "not yet" must keep matching after teaching the splitter about "yet".
		{"Tests are not yet complete", true}, {"not yet done", true},
		// Splitting on and/while must not turn a completed second clause into a gap.
		{"No errors and all checks pass", false},
		{"Nothing failed and deployment is complete", false},
		{"No blockers while the release is live", false},
	} {
		if got := EvidenceHasGap(tc.text); got != tc.gap {
			t.Errorf("%q: gap=%v want %v", tc.text, got, tc.gap)
		}
	}
}
