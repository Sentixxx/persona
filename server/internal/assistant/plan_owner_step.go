package assistant

import (
	"reflect"
	"slices"
	"strings"
)

// The owner's own kinds of step a planned task can declare (PlanTask.OwnerStep): what keeps a plan waiting for the
// owner's Start when its supervisor releases it. Kinds 4, 3 and 5 of the six the owner decides (card_layers.go).
const (
	ownerStepMoney        = "money"
	ownerStepOutward      = "outward"
	ownerStepIrreversible = "irreversible"
)

func validOwnerStep(step string) bool {
	switch step {
	case "", ownerStepMoney, ownerStepOutward, ownerStepIrreversible:
		return true
	}
	return false
}

func planOwnerStep(tasks []PlanTask) string {
	step := ""
	for _, t := range tasks {
		if t.OwnerStep == ownerStepIrreversible {
			return ownerStepIrreversible
		}
		if step == "" {
			step = t.OwnerStep
		}
	}
	return step
}

func irreversibleScopeChanged(before, after, edit PlanTask) bool {
	changed := func(value, original string) bool {
		return value != "" && strings.TrimSpace(value) != original
	}
	return before.Title != after.Title || before.Prompt != after.Prompt || before.Machine != after.Machine ||
		before.Cwd != after.Cwd || before.MachinePolicy != after.MachinePolicy || before.Permission != after.Permission ||
		before.ForceMachine != after.ForceMachine || before.ForceReason != after.ForceReason ||
		!reflect.DeepEqual(before.Workspace, after.Workspace) ||
		changed(edit.Goal, before.Goal) || changed(edit.Context, before.Context) || changed(edit.Repo, before.Repo) ||
		changed(edit.Host, before.Host) || changed(edit.Pool, before.Pool) || changed(edit.OwnerStep, before.OwnerStep) ||
		changed(edit.Continues, before.Continues) || changed(edit.ReuseTodo, before.ReuseTodo) || changed(edit.TodoID, before.TodoID) ||
		changed(edit.ScopeRevision, before.ScopeRevision) || changed(edit.Parent, before.Parent) ||
		edit.Schedule != "" || edit.ScheduleTitle != "" || edit.ScheduleBasis != "" ||
		edit.Brief != nil && !reflect.DeepEqual(before.Brief, edit.Brief) ||
		edit.WriteScope != nil && !reflect.DeepEqual(before.WriteScope, edit.WriteScope) ||
		edit.WorkspaceResolved != nil && !reflect.DeepEqual(before.WorkspaceResolved, edit.WorkspaceResolved) ||
		edit.DoneWhen != nil && !slices.Equal(before.DoneWhen, edit.DoneWhen) ||
		edit.OutOfBounds != nil && !slices.Equal(before.OutOfBounds, edit.OutOfBounds)
}

// planCardSource is the card ledger's source for a plan waiting for Start: the owner step it waits for, or the plain
// plan card (none of the six) when it waits for something else.
func planCardSource(step string) string {
	switch step {
	case ownerStepMoney:
		return cardPlanMoney
	case ownerStepOutward:
		return cardPlanOutward
	case ownerStepIrreversible:
		return cardPlanIrreversible
	}
	return cardPlanWaiting
}
