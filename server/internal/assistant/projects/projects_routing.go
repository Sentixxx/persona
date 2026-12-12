package projects

import (
	"cmp"
	"context"
	"crypto/sha256"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/project/projectadapt"
	"github.com/nwverse/persona/server/internal/wireids"
)

const treeRoutingSettingsKey = "assistant.session_routing.v2"
const routingProjectRulePrefix = "studio-"

// repairProjectRouting imports the legacy settings once. The saved v2 row and
// all tree changes commit together in PostgreSQL.
func (c *Component) repairProjectRouting(ctx context.Context) error {
	c.routing.writeMu.Lock()
	defer c.routing.writeMu.Unlock()
	return c.repairProjectRoutingLocked(ctx)
}

func (c *Component) repairProjectRoutingLocked(ctx context.Context) error {
	cfg, err := c.readSessionRoutingConfig(ctx, true)
	if err != nil {
		return err
	}
	if cfg.treeProjects {
		return nil
	}
	return c.saveTreeRoutingLocked(ctx, cfg, true, false)
}

func (c *Component) saveTreeRoutingLocked(ctx context.Context, cfg SessionRoutingConfig, repair, requireRevisions bool) error {
	if err := c.initializeProjectTree(ctx); err != nil {
		return err
	}
	store := c.projectStore()
	legacy := cloneSessionRoutingConfig(cfg)
	legacy.Projects, legacy.Rules = cfg.Projects, cfg.Rules
	replaceRules := !repair && cfg.Rules != nil
	if !repair {
		before, err := c.readSessionRoutingConfig(ctx, false)
		if err != nil {
			return err
		}
		cfg.LegacyRuleOrder = before.LegacyRuleOrder
		if replaceRules {
			cfg.LegacyRuleOrder = routingRuleOrder(legacy)
		}
		if cfg.Rules == nil {
			cfg.Rules = before.Rules
		}
	} else {
		cfg.LegacyRuleOrder = routingRuleOrder(legacy)
	}
	cfg.ProjectTreeRevision, cfg.RulesetRevision = "", nil
	settings, _ := c.host.SettingsLastGood(ctx)
	leads := c.host.LeaderNames(ctx, settings.leaders)
	cfg.Rules = slices.DeleteFunc(slices.Clone(cfg.Rules), func(r SessionRouteRule) bool {
		return (repair || replaceRules) && (r.ProjectID != "" || leads[r.DirectionID] != "" && r.DirectionID != cfg.GeneralMasterID)
	})
	cfg.Projects = nil
	cfg.GeneralMasterID = ""
	for _, p := range legacy.Projects {
		delete(cfg.MasterEscalations, p.MasterID)
	}
	for _, rule := range legacy.Rules {
		if leads[rule.DirectionID] != "" && rule.DirectionID != legacy.GeneralMasterID {
			delete(cfg.MasterEscalations, rule.DirectionID)
		}
	}
	var retired []assistantwire.ProjectRecord
	err := store.SaveProjectRouting(ctx, treeRoutingSettingsKey, legacy.GeneralMasterID, cfg, repair, replaceRules,
		func(current []assistantwire.ProjectRecord, set assistantwire.ProjectRuleset) ([]assistantwire.ProjectRecord, []assistantwire.ProjectRule, error) {
			if !repair && requireRevisions && (legacy.Projects != nil || replaceRules) {
				if legacy.ProjectTreeRevision != projectRoutingRevision(current) ||
					legacy.RulesetRevision == nil || *legacy.RulesetRevision != set.Revision {
					return nil, nil, db.ErrProjectConflict
				}
			}
			updates, rules, err := planTreeRouting(legacy, current, set, leads, repair, time.Now().UTC())
			for _, p := range updates {
				if p.Status == "archived" {
					retired = append(retired, p)
				}
			}
			return updates, rules, err
		})
	if err != nil {
		return err
	}
	if genID := strings.TrimSpace(legacy.GeneralMasterID); genID != "" && !slices.Contains(settings.leaders, genID) {
		if _, _, _, merr := c.host.MakeDirection(ctx, genID, "", "", ""); merr != nil {
			c.host.Logf("assistant: ensure general master %s resident: %v", genID, merr)
		}
	}
	for _, p := range retired {
		c.retireProjectManager(context.WithoutCancel(ctx), p)
	}
	if _, durable := store.(db.ProjectStore); durable {
		c.invalidateSessionRouting()
		c.syncRunsOnConnections(ctx)
		c.queueProjectSort(nil, false, true)
		return nil
	}
	if st := c.host.Store(); st != nil {
		if err := st.PutSetting(ctx, treeRoutingSettingsKey, cfg); err != nil {
			return err
		}
	}
	// The fallback project store is ephemeral, alongside the settings it serves.
	cfg.treeProjects = true
	c.routing.mu.Lock()
	c.routing.stored = cloneSessionRoutingConfig(cfg)
	c.routing.loaded = true
	c.routing.gen++
	c.routing.mu.Unlock()
	c.syncRunsOnConnections(ctx)
	c.queueProjectSort(nil, false, true)
	c.host.SnapshotStale()
	return nil
}

func planTreeRouting(cfg SessionRoutingConfig, current []assistantwire.ProjectRecord, old assistantwire.ProjectRuleset,
	leads map[string]string, repair bool, now time.Time,
) ([]assistantwire.ProjectRecord, []assistantwire.ProjectRule, error) {
	byID := make(map[string]assistantwire.ProjectRecord, len(current))
	byLead := make(map[string]string, len(current))
	byLegacyID := make(map[string]assistantwire.ProjectRecord)
	reserved := make(map[string]bool, len(current))
	for _, p := range current {
		id := string(p.ID)
		byID[id], reserved[id] = p, true
		if p.MasterDirectionID != "" {
			byLead[p.MasterDirectionID.String()] = id
		}
		for _, alias := range p.Aliases {
			if projectadapt.ValidateProjectID(alias) != nil {
				byLegacyID[alias] = p
			}
		}
	}

	if !repair && cfg.Projects == nil && cfg.Rules == nil {
		return nil, old.Rules, nil
	}
	entries := slices.Clone(cfg.Projects)
	definedLeads := make(map[string]bool)
	definedIDs := make(map[string]bool)
	if !repair && cfg.Projects == nil {
		for id, p := range byID {
			definedIDs[id], definedLeads[p.MasterDirectionID.String()] = true, true
		}
	}
	for _, p := range entries {
		definedIDs[p.ID] = true
		if normalized := byLegacyID[p.ID]; normalized.ID != "" {
			definedIDs[string(normalized.ID)] = true
		}
		if p.MasterID != "" {
			definedLeads[p.MasterID] = true
		}
	}
	// The old studio derived a project from a folder rule and its lead.
	// Use the best matching rule for the default pool and preserve all recipients.
	orderedRules := sortSessionRouteRules(cfg.Rules)
	for _, r := range cfg.Rules {
		if !r.Enabled {
			orderedRules = append(orderedRules, r)
		}
	}
	for _, r := range orderedRules {
		if r.DirectionID == "" || r.DirectionID == cfg.GeneralMasterID || definedLeads[r.DirectionID] || definedIDs[r.ProjectID] {
			continue
		}
		if leads[r.DirectionID] == "" && byLead[r.DirectionID] == "" {
			continue
		}
		id := cmp.Or(r.ProjectID, "lead_"+r.DirectionID)
		entries = append(entries, RoutingProject{
			ID: id, Name: cmp.Or(r.ProjectName, leads[r.DirectionID], r.DirectionID), MasterID: r.DirectionID,
			Enabled: true,
		})
		definedLeads[r.DirectionID], definedIDs[id] = true, true
	}
	for i := range entries {
		entries[i].ReportTo = slices.Clone(entries[i].ReportTo)
		for _, r := range orderedRules {
			if r.ProjectID == entries[i].ID || r.ProjectID == "" && r.DirectionID != "" && r.DirectionID == entries[i].MasterID {
				entries[i].DefaultPoolID = cmp.Or(entries[i].DefaultPoolID, r.PoolID)
				for _, recipient := range r.ReportTo {
					if !slices.Contains(entries[i].ReportTo, recipient) {
						entries[i].ReportTo = append(entries[i].ReportTo, recipient)
					}
				}
			}
		}
	}

	targets, leadTargets := make(map[string]assistantwire.ProjectID), make(map[string]assistantwire.ProjectID)
	if !repair && cfg.Projects == nil {
		for _, p := range current {
			targets[string(p.ID)], leadTargets[p.MasterDirectionID.String()] = p.ID, p.ID
		}
	}
	var updates []assistantwire.ProjectRecord
	for _, entry := range entries {
		id := cmp.Or(entry.ProjectID, entry.ID)
		p := byID[id]
		if repair && p.ID == "" {
			p = byLegacyID[id]
		}
		if repair && p.ID != "" && !strings.EqualFold(p.Name, entry.Name) {
			p = assistantwire.ProjectRecord{}
		}
		if repair && p.ID == "" && entry.MasterID != "" {
			// A derived/renamed entry may reuse the binding, but never steal
			// the lead from another entry with its own legacy ID.
			if bound := byLead[entry.MasterID]; bound != "" && !definedIDs[bound] && strings.EqualFold(byID[bound].Name, entry.Name) {
				p = byID[bound]
			}
		}
		before := p
		if p.ID == "" {
			if projectadapt.ValidateProjectID(id) != nil || reserved[id] {
				id = normalizeLegacyProjectID(id, reserved)
			}
			p.ID, p.CreatedAt = assistantwire.ProjectID(id), now
			reserved[id] = true
			if !repair || byLead[entry.MasterID] == "" {
				p.MasterDirectionID = wireids.ConversationID(entry.MasterID)
				if p.MasterDirectionID != "" {
					byLead[entry.MasterID] = id
				}
			}
		} else if !repair && entry.MasterID != "" && p.MasterDirectionID.String() != entry.MasterID {
			return nil, nil, db.ErrProjectManagerBound
		}
		p.Name, p.Description, p.DefaultPool = entry.Name, entry.Description, entry.DefaultPoolID
		p.EscalationTargets = slices.Clone(entry.EscalationTargets)
		if len(p.EscalationTargets) == 0 {
			p.EscalationTargets = slices.Clone(cfg.MasterEscalations[entry.MasterID])
		}
		p.ReportTo = slices.Clone(entry.ReportTo)
		if p.Status != "archived" && p.Status != "merged" {
			p.Status = "active"
			if !entry.Enabled {
				p.Status = "paused"
			}
		}
		p.UpdatedAt = now
		targets[entry.ID] = p.ID
		if entry.MasterID != "" && p.MasterDirectionID.String() == entry.MasterID {
			leadTargets[entry.MasterID] = p.ID
		}
		validating := p
		validating.Revision = max(1, p.Revision)
		if _, err := projectadapt.NormalizeProject(validating); err != nil {
			return nil, nil, err
		}
		if p.Revision == 0 || !reflect.DeepEqual(before.ProjectSpec, p.ProjectSpec) {
			updates = append(updates, p)
		}
	}
	if !repair && cfg.Projects != nil {
		for _, p := range current {
			if p.Status == "archived" || p.Status == "merged" || slices.ContainsFunc(entries, func(entry RoutingProject) bool {
				return targets[entry.ID] == p.ID
			}) {
				continue
			}
			p.Status, p.MergedInto, p.UpdatedAt = "archived", "", now
			updates = append(updates, p)
		}
	}

	// Translate the actual legacy match order, including priority, machine
	// specificity, and path length. IDs of existing studio rules survive edits.
	ruleConfig := cfg
	ruleConfig.Projects = slices.Clone(cfg.Projects)
	for i := range ruleConfig.Projects {
		ruleConfig.Projects[i].Enabled = true
	}
	input := compiledRouteRules(ruleConfig)
	for _, r := range cfg.Rules {
		if !r.Enabled {
			input = append(input, r)
		}
	}
	for _, entry := range entries {
		if len(entry.FolderRules) == 0 || entry.MachineID != entry.FolderRules[0].MachineID {
			continue
		}
		// Keep each retained folder on its original computer. A machine
		// edit in the studio applies to the project folder list as a whole.
		for _, f := range entry.FolderRules {
			if f.Enabled && !slices.Contains(entry.Folders, f.Pattern) {
				continue
			}
			input = slices.DeleteFunc(input, func(r SessionRouteRule) bool {
				return r.ProjectID == entry.ID && r.Pattern == f.Pattern && strings.HasPrefix(r.ID, entry.ID+":f")
			})
			f.ProjectID, f.DirectionID = entry.ID, entry.MasterID
			input = append(input, f)
		}
	}
	slices.SortStableFunc(input, func(a, b SessionRouteRule) int {
		if a.Enabled != b.Enabled {
			if a.Enabled {
				return -1
			}
			return 1
		}
		return cmp.Compare(b.Priority, a.Priority)
	})
	var kept []assistantwire.ProjectRule
	for _, r := range old.Rules {
		if strings.HasPrefix(string(r.ID), routingProjectRulePrefix) {
			if cfg.Projects == nil && (cfg.Rules == nil || r.RoutingSource != RouteSourceRule) {
				kept = append(kept, r)
			}
			continue
		}
		if repair && strings.HasPrefix(string(r.ID), "legacy-") && r.Note == "migrated from project signals" &&
			len(r.Conditions.Folders) != 0 && slices.ContainsFunc(entries, func(entry RoutingProject) bool { return targets[entry.ID] == r.ProjectID }) {
			continue
		}
		idx := slices.IndexFunc(entries, func(entry RoutingProject) bool { return targets[entry.ID] == r.ProjectID })
		if !repair && idx >= 0 && folderOnlySessionRule(r) && slices.Equal(r.SubjectKinds, []string{"session"}) {
			entry := entries[idx]
			remaining := slices.DeleteFunc(slices.Clone(r.Conditions.Folders), func(f assistantwire.ProjectFolder) bool {
				return !slices.Contains(entry.Folders, f.Pattern) && r.Enabled ||
					!slices.ContainsFunc(entry.FolderRules, func(ref SessionRouteRule) bool {
						return ref.StorageRuleID == string(r.ID) && ref.MachineID == f.MachineID.String() && ref.Pattern == f.Pattern
					})
			})
			if len(remaining) == 0 {
				continue
			}
			if !slices.Equal(remaining, r.Conditions.Folders) {
				r.UpdatedAt = now
				r.Conditions.Folders = remaining
			}
		}
		kept = append(kept, r)
	}
	oldByID := make(map[assistantwire.ProjectRuleID]assistantwire.ProjectRule, len(old.Rules))
	for _, r := range old.Rules {
		oldByID[r.ID] = r
	}
	seen := make(map[[3]string]bool)
	for _, r := range kept {
		if folderOnlySessionRule(r) {
			for _, f := range r.Conditions.Folders {
				seen[[3]string{string(r.ProjectID), f.MachineID.String(), f.Pattern}] = true
			}
		}
	}
	for _, r := range input {
		target := targets[r.ProjectID]
		if r.ProjectID == "" {
			target = leadTargets[r.DirectionID]
		}
		if target == "" {
			continue
		}
		folder := assistantwire.ProjectFolder{MachineID: wireids.MachineID(cmp.Or(r.MachineID, sessionRouteMachineAll)), Pattern: r.Pattern}
		key := [3]string{string(target), folder.MachineID.String(), folder.Pattern}
		if seen[key] {
			continue
		}
		seen[key] = true
		id := assistantwire.ProjectRuleID(fmt.Sprintf("%s%x", routingProjectRulePrefix, sha256.Sum256([]byte(strings.Join(key[:], "\x00")))))
		source := r.Source
		if source == "" && r.ProjectID == "" {
			source = RouteSourceRule
		}
		spec := assistantwire.ProjectRuleSpec{Enabled: r.Enabled, ProjectID: target, RoutingRuleID: assistantwire.ProjectRuleID(r.ID), RoutingSource: source, SubjectKinds: []string{"session"},
			Conditions: assistantwire.ProjectRuleConditions{Folders: []assistantwire.ProjectFolder{folder}}}
		saved := oldByID[id]
		spec.NodeKey = saved.NodeKey
		rule := assistantwire.ProjectRule{ID: id, ProjectRuleSpec: spec, CreatedAt: cmp.Or(saved.CreatedAt, now), UpdatedAt: now}
		if db.SameProjectRuleSpec(spec, saved.ProjectRuleSpec) {
			rule.UpdatedAt = saved.UpdatedAt
		}
		normalized, err := projectadapt.NormalizeProjectRule(rule)
		if err != nil {
			return nil, nil, err
		}
		kept = append(kept, normalized)
	}
	for i := range kept {
		kept[i].Priority = int64(i+1) * 10
	}
	return updates, kept, nil
}

// RoutingFolder is one project folder together with the machine it is scoped to.
// MachineID "*" means the folder applies on every machine.
type RoutingFolder struct {
	MachineID string `json:"machine_id"`
	Pattern   string `json:"pattern"`
}

// routingFolderScopes keeps every enabled folder rule's (machine_id, pattern)
// pair. Dropping the machine would let a folder bound to one machine appear to
// own the same path on every other machine.
func routingFolderScopes(rules []SessionRouteRule) []RoutingFolder {
	var scopes []RoutingFolder
	for _, r := range rules {
		f := RoutingFolder{MachineID: cmp.Or(strings.TrimSpace(r.MachineID), sessionRouteMachineAll), Pattern: r.Pattern}
		if r.Enabled && f.Pattern != "" && !slices.Contains(scopes, f) {
			scopes = append(scopes, f)
		}
	}
	return scopes
}

// routingFolderPatterns is the pattern-only list kept for the settings wire shape.
// Anything that reasons about ownership must use routingFolderScopes instead.
func routingFolderPatterns(rules []SessionRouteRule) []string {
	var patterns []string
	for _, f := range routingFolderScopes(rules) {
		if !slices.Contains(patterns, f.Pattern) {
			patterns = append(patterns, f.Pattern)
		}
	}
	return patterns
}

// routingProjectFolderScopes returns a project's machine-scoped folders. Tree
// projects carry their folder rules; legacy projects share one machine id.
func routingProjectFolderScopes(p RoutingProject) []RoutingFolder {
	if len(p.FolderRules) != 0 {
		return routingFolderScopes(p.FolderRules)
	}
	machine := cmp.Or(strings.TrimSpace(p.MachineID), sessionRouteMachineAll)
	var scopes []RoutingFolder
	for _, pattern := range p.Folders {
		if f := (RoutingFolder{MachineID: machine, Pattern: pattern}); pattern != "" && !slices.Contains(scopes, f) {
			scopes = append(scopes, f)
		}
	}
	return scopes
}

func folderOnlySessionRule(r assistantwire.ProjectRule) bool {
	c := r.Conditions
	return slices.Contains(r.SubjectKinds, "session") && len(c.Folders) != 0 &&
		len(c.Repos)+len(c.Keywords)+len(c.Channels)+len(c.ChannelRefs) == 0
}

// projectRoutingView projects the same Projects and folder rules into the old studio shape.
func (c *Component) projectRoutingView(ctx context.Context, cfg SessionRoutingConfig) (SessionRoutingConfig, []SessionRouteRule) {
	if cfg.ProjectModelSort == nil {
		defaults := defaultProjectModelSortSettings()
		cfg.ProjectModelSort = &defaults
	}
	if !cfg.treeProjects {
		return cfg, compiledRouteRules(cfg)
	}
	store := c.projectStore()
	projects, pErr := store.ListProjects(ctx)
	set, rErr := store.ProjectRules(ctx)
	unsorted, uErr := store.UnsortedProjectManager(ctx)
	if pErr != nil || rErr != nil || uErr != nil {
		c.host.Logf("assistant: tree routing: projects=%v rules=%v unsorted=%v", pErr, rErr, uErr)
		return cfg, sortSessionRouteRules(cfg.Rules)
	}
	cfg.GeneralMasterID = unsorted
	cfg.ProjectTreeRevision, cfg.RulesetRevision = projectRoutingRevision(projects), &set.Revision
	cfg.Projects = []RoutingProject{}
	byID := make(map[assistantwire.ProjectID]int)
	cfg.archivedManagers = nil
	for _, p := range projects {
		if p.Status == "archived" || p.Status == "merged" {
			cfg.archivedManagers = append(cfg.archivedManagers, p.MasterDirectionID.String())
			continue
		}
		byID[p.ID] = len(cfg.Projects)
		cfg.Projects = append(cfg.Projects, RoutingProject{
			ID: string(p.ID), ProjectID: string(p.ID), NodeKey: p.NodeKey, Name: p.Name, Description: p.Description,
			MachineID: sessionRouteMachineAll, MasterID: p.MasterDirectionID.String(), DefaultPoolID: p.DefaultPool,
			EscalationTargets: p.EscalationTargets, ReportTo: p.ReportTo, Enabled: p.Status == "active",
		})
	}
	matched := make([]SessionRouteRule, 0, len(cfg.Rules)+len(set.Rules))
	for _, rule := range set.Rules {
		idx, ok := byID[rule.ProjectID]
		if !ok || !folderOnlySessionRule(rule) {
			continue
		}
		p := &cfg.Projects[idx]
		for _, f := range rule.Conditions.Folders {
			r := SessionRouteRule{ID: string(cmp.Or(rule.RoutingRuleID, rule.ID)), Source: rule.RoutingSource, StorageRuleID: string(rule.ID), MachineID: f.MachineID.String(), Pattern: f.Pattern, ProjectID: p.ID,
				ProjectName: p.Name, DirectionID: p.MasterID, ReportTo: p.ReportTo, PoolID: p.DefaultPoolID,
				Enabled: rule.Enabled, Priority: -int(rule.Priority)}
			p.FolderRules = append(p.FolderRules, r)
			if rule.Enabled && p.Enabled {
				matched = append(matched, r)
			}
		}
	}
	for i := range cfg.Projects {
		p := &cfg.Projects[i]
		p.Folders = routingFolderPatterns(p.FolderRules)
		if len(p.FolderRules) != 0 {
			p.Priority = p.FolderRules[0].Priority
			p.MachineID = p.FolderRules[0].MachineID
		}
	}
	return cfg, mergeRoutingRules(sortSessionRouteRules(cfg.Rules), matched, cfg.LegacyRuleOrder)
}

// projectRoutingRevision identifies the project definitions in the routing view.
func projectRoutingRevision(projects []assistantwire.ProjectRecord) string {
	rows := slices.Clone(projects)
	slices.SortFunc(rows, func(a, b assistantwire.ProjectRecord) int { return cmp.Compare(a.ID, b.ID) })
	hash := sha256.New()
	for _, p := range rows {
		fmt.Fprintln(hash, p.ID, p.Revision, p.NodeKey)
	}
	return fmt.Sprintf("%x", hash.Sum(nil))
}

func routingRuleOrder(cfg SessionRoutingConfig) [][2]string {
	keys := make([][2]string, 0)
	for _, r := range compiledRouteRules(cfg) {
		keys = append(keys, [2]string{r.MachineID, r.Pattern})
	}
	return keys
}

// Keep the tree rules in ruleset order and insert each retained route at
// its former place among the migrated folder rules.
func mergeRoutingRules(retained, tree []SessionRouteRule, order [][2]string) []SessionRouteRule {
	positions := make(map[[2]string]int, len(order))
	for i, key := range order {
		if _, found := positions[key]; !found {
			positions[key] = i + 1
		}
	}
	out := make([]SessionRouteRule, 0, len(retained)+len(tree))
	for _, r := range retained {
		position := positions[[2]string{r.MachineID, r.Pattern}]
		// Include any tree rules that must stay ahead of a migrated
		// rule, even if those rules were added after the import.
		before := 0
		for i, t := range tree {
			if next := positions[[2]string{t.MachineID, t.Pattern}]; next != 0 && next < position {
				before = i + 1
			}
		}
		out = append(out, tree[:before]...)
		tree = tree[before:]
		out = append(out, r)
	}
	return append(out, tree...)
}
