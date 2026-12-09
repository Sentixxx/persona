// Package supervisionadapt converts persisted topology into the supervision domain.
//
//persona:layer adapter
package supervisionadapt

import (
	"fmt"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision/supervisionwire"
	"github.com/nwverse/persona/server/internal/proto"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/agentref"
	"github.com/nwverse/persona/server/internal/agentref/agentrefadapt"
	"github.com/nwverse/persona/server/internal/assistant/task/supervision"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// Record is one immutable derivation input and its optional output. Bound uses
// machine/session pairs; aliases resolve only when they name a unique node.
type Record struct {
	Bound                                [][2]string
	Nodes                                []supervisionwire.NodeRecord
	Supervisor, Machine, Session, Status string
}

// TreeSupervisor derives only from topology. It does not supply a Main fallback,
// mutate its input, or treat an ambiguous runtime alias as placement evidence.
func TreeSupervisor(input Record) (Record, error) {
	out := Record{}
	exact := map[[2]string]int{}
	aliases := map[[2]string][]int{}
	for i, n := range input.Nodes {
		key := [2]string{n.MachineID, n.SessionID}
		if _, exists := exact[key]; exists {
			return out, fmt.Errorf("duplicate supervision node")
		}
		exact[key] = i
		if n.ResumeHandle != "" {
			machine := string(n.RuntimeMachine)
			if machine == "" {
				machine = n.MachineID
			}
			key = [2]string{machine, n.ResumeHandle}
			aliases[key] = append(aliases[key], i)
		}
		for _, alias := range n.SupervisorAliases {
			machine, session, ok := strings.Cut(alias, "/")
			if ok {
				key := [2]string{machine, session}
				if !slices.Contains(aliases[key], i) {
					aliases[key] = append(aliases[key], i)
				}
			}
		}
	}
	canonical := func(key [2]string) ([2]string, bool) {
		if _, ok := exact[key]; ok {
			return key, true
		}
		if candidates := aliases[key]; len(candidates) == 1 {
			n := input.Nodes[candidates[0]]
			return [2]string{n.MachineID, n.SessionID}, true
		}
		return key, false
	}
	var nodes []supervision.Node
	for _, n := range input.Nodes {
		ref, failure := outcome.Unpack(agentref.ParseRef(n.MachineID, n.SessionID))
		if failure != nil {
			return out, fmt.Errorf("invalid supervision node identity")
		}
		parent := opt.None[agentref.Ref]()
		if n.ParentMachineID != "" || n.ParentSessionID != "" {
			key, _ := canonical([2]string{n.ParentMachineID, n.ParentSessionID})
			p, failure := outcome.Unpack(agentref.ParseRef(key[0], key[1]))
			if failure != nil {
				return out, fmt.Errorf("invalid supervision parent identity")
			}
			parent = opt.Some(p)
		}
		role, availability := supervision.RoleWorker(), supervision.AvailabilityAvailable()
		if n.Assistant {
			role = supervision.RoleAssistant()
		}
		if n.Hibernated {
			availability = supervision.AvailabilityHibernated()
		}
		if n.State == proto.SessionTreeStateArchived {
			availability = supervision.AvailabilityArchived()
		}
		node, invalid := outcome.Unpack(supervision.NewNode(ref, parent, role, availability))
		if invalid != nil {
			return out, fmt.Errorf("invalid supervision node")
		}
		nodes = append(nodes, node)
	}
	var refs []agentref.Ref
	for _, key := range input.Bound {
		key, ok := canonical(key)
		if !ok {
			out.Status = "broken_tree"
			return out, nil
		}
		ref, failure := outcome.Unpack(agentref.ParseRef(key[0], key[1]))
		if failure != nil {
			return out, fmt.Errorf("invalid supervision binding")
		}
		refs = append(refs, ref)
	}
	bound, failure := outcome.Unpack(supervision.NewBoundNodes(refs))
	if failure != nil {
		return out, fmt.Errorf("invalid supervision bindings")
	}
	tree, failure := outcome.Unpack(supervision.NewTree(nodes))
	if failure != nil {
		return out, fmt.Errorf("invalid supervision topology")
	}
	resolution, failure := outcome.Unpack(supervision.TreeSupervisor(bound, tree))
	if failure != nil {
		return out, fmt.Errorf("supervision derivation failed")
	}
	w := resolutionWriter{}
	resolution.Accept(&w)
	out.Machine, out.Session, out.Status = w.machine, w.session, w.status
	if w.status == "chosen" {
		n := input.Nodes[exact[[2]string{w.machine, w.session}]]
		out.Supervisor = n.Supervisor
		if out.Supervisor == "" {
			out.Supervisor = w.machine + "/" + w.session
		}
	}
	return out, nil
}

type resolutionWriter struct{ machine, session, status string }

func (w *resolutionWriter) VisitResolution(result supervision.Result, supervisor opt.Option[agentref.Ref]) {
	result.Accept(w)
	supervisor.Match(func(ref agentref.Ref) {
		r := agentrefadapt.Wire(ref)
		w.machine, w.session = r.MachineID, r.SessionID
	}, func() {})
}
func (w *resolutionWriter) VisitChosen()           { w.status = "chosen" }
func (w *resolutionWriter) VisitUnbound()          { w.status = "unbound" }
func (w *resolutionWriter) VisitNoAncestor()       { w.status = "no_ancestor" }
func (w *resolutionWriter) VisitNoCommonAncestor() { w.status = "no_common_ancestor" }
func (w *resolutionWriter) VisitBrokenTree()       { w.status = "broken_tree" }
