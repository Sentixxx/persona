package node

import "context"

type launcherPurposeKey struct{}

const (
	launcherPurposeAssistant = "assistant"
	launcherPurposeModelRun  = "model_run"
)

// withLauncherPurpose attaches a recognized launchers.check / launchers.models purpose to ctx:
//   - "assistant": discovery and checks follow the process that runs the conversation,
//     independently of the computer's engine for ordinary Agents.
//   - "model_run": launchers.check exercises the isolated model.run path for Antigravity so
//     background model-group tests catch wrapper or isolation failures under HOME=isoHome.
func withLauncherPurpose(ctx context.Context, purpose string) context.Context {
	switch purpose {
	case launcherPurposeAssistant, launcherPurposeModelRun:
		return context.WithValue(ctx, launcherPurposeKey{}, purpose)
	default:
		return ctx
	}
}

func assistantLauncherPurpose(ctx context.Context) bool {
	purpose, _ := ctx.Value(launcherPurposeKey{}).(string)
	return purpose == launcherPurposeAssistant
}

func modelRunLauncherPurpose(ctx context.Context) bool {
	purpose, _ := ctx.Value(launcherPurposeKey{}).(string)
	return purpose == launcherPurposeModelRun
}
