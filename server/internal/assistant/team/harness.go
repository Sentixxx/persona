package team

import "github.com/nwverse/persona/server/internal/domainkit/defect"

// Target is the project context on a machine. The zero Target is a machine without a project.
type Target struct{ target uint8 }

const (
	projectPresent = 1 << iota
	directoryPresent
)

func ParseTarget(hasProject, hasDirectory bool) Target {
	var target Target
	if hasProject {
		target.target |= projectPresent
	}
	if hasDirectory {
		target.target |= directoryPresent
	}
	return target
}

// Harness specifies a workspace and approval policy. The zero Harness is disabled.
type Harness struct{ harness uint8 }

type HarnessVisitor interface {
	VisitOff()
	VisitReadExisting()
	VisitReadScratch()
	VisitWriteIsolated()
	VisitWriteScratch()
	VisitDeployExisting()
	VisitDeployWithoutDirectory()
}

const (
	readExisting = iota + 1
	readScratch
	writeIsolated
	writeScratch
	deployExisting
	deployWithoutDirectory
)

func (harness Harness) Accept(visitor HarnessVisitor) {
	switch harness.harness {
	case 0:
		visitor.VisitOff()
	case readExisting:
		visitor.VisitReadExisting()
	case readScratch:
		visitor.VisitReadScratch()
	case writeIsolated:
		visitor.VisitWriteIsolated()
	case writeScratch:
		visitor.VisitWriteScratch()
	case deployExisting:
		visitor.VisitDeployExisting()
	case deployWithoutDirectory:
		visitor.VisitDeployWithoutDirectory()
	}
}

// Resolve requests isolation for project writes even when a working directory exists.
func Resolve(work Intent, machine Target, layers Layers) Harness {
	if work == (Intent{}) {
		defect.Raise("team.Resolve", "the zero Intent")
	}
	if layers == LayersDisabled() {
		return Harness{}
	}
	switch work.intent {
	case "write":
		if machine.target&projectPresent != 0 {
			return Harness{writeIsolated}
		}
		return Harness{writeScratch}
	case "ops":
		if machine.target&directoryPresent != 0 {
			return Harness{deployExisting}
		}
		return Harness{deployWithoutDirectory}
	default:
		if machine.target&directoryPresent != 0 {
			return Harness{readExisting}
		}
		return Harness{readScratch}
	}
}
