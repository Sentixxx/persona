// Package teamadapt translates a front conversation's model output and manager
// snapshots into validated directives, routing decisions and prompt data.
//
// Use a fresh Filter per reply. Forward each nonempty Delta, including the one
// returned by Finish. Store the final Text, which trims trailing whitespace.
//
//	var filter teamadapt.Filter
//	request.OnDelta = func(chunk string) {
//		if delta := filter.Feed(chunk).Delta; delta != "" {
//			send(delta)
//		}
//	}
//	_, err := client.Chat(ctx, request)
//	result := filter.Finish()
//	if result.Delta != "" {
//		send(result.Delta)
//	}
//
// Dispatch only after a successful reply. No opening tag means there is no
// control message. An unclosed block or Trailing text needs correction.
//
//	if err == nil && result.Opened && result.Closed && !result.Trailing {
//		directives, problems := teamadapt.ParseDirectives(result.RawJSON, allowNew)
//		if len(problems) != 0 {
//			requestCorrection(errors.Join(problems...).Error())
//		}
//		for _, directive := range directives {
//			key, keyErr := teamadapt.Key(conversation, turn, directive.ID)
//			if keyErr == nil {
//				propose(key.Key, directive)
//			}
//		}
//	}
//
// ParseKey returns Conversation, Turn and ID. Validate stored state with
// ParseState before checking transitions or resuming work.
//
//	state, err := teamadapt.ParseState(stored)
//	if err == nil {
//		action := teamadapt.Recover(state, delivered).Action
//		if action == "mark_dispatched" && state.CanTransition(team.StateDispatched()) {
//			saveState(teamadapt.StoreState(team.StateDispatched()).State)
//		}
//	}
//
// Recovery actions are dispatch, hold, redeliver (same key), mark_dispatched
// and none. Initialize a Registry once per manager, registering custom policies
// before concurrent reads. Each lookup reports an unknown name in Fallback.
// Candidate records use RouteID, RouteKey, State and Readonly. For a project,
// a new route binds its existing leader. A new write workspace requires an
// isolated worktree. CanIsolate is available to custom policies.
//
//	var policies teamadapt.Registry
//	directive.Candidates = candidates
//	directive.HasLeader, directive.AllowNew = hasLeader, allowNew
//	decision := policies.Decide("default-main", directive)
//	harness := policies.Resolve("off", teamadapt.Record{
//		Intent: directive.Intent, HasProject: hasProject,
//		HasDirectory: hasDirectory, CanIsolate: canIsolate,
//	})
//	summary := policies.Build("default", teamadapt.Record{
//		RouteKey: routeKey, Text: lastReply, Status: status, Links: links,
//	})
//	promptText := teamadapt.RenderDigest(summary).Text
//
// Check decision.Kind and harness.Allowed before acting. The opt-in harness
// policy is named "default". The default harness policy is "off".
//
//persona:layer adapter
package teamadapt
