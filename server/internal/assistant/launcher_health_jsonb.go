package assistant

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func (stored *healthStore) sanitize() bool {
	changed := false
	clean := func(value string) string {
		if !strings.ContainsRune(value, '\x00') {
			return value
		}
		changed = true
		return strings.ReplaceAll(value, "\x00", "")
	}
	cleanList := func(values []string) []string {
		for index, value := range values {
			if strings.ContainsRune(value, '\x00') {
				values = slices.Clone(values)
				for pos := index; pos < len(values); pos++ {
					values[pos] = clean(values[pos])
				}
				break
			}
		}
		return values
	}
	for index := range stored.Records {
		record := &stored.Records[index]
		record.Machine, record.Launcher = clean(record.Machine), clean(record.Launcher)
		record.Channel, record.ChannelKind = clean(record.Channel), proto.ChannelKind(clean(string(record.ChannelKind)))
		record.QuotaScope, record.Agent = clean(record.QuotaScope), clean(record.Agent)
		record.State, record.Kind, record.Error = clean(record.State), clean(record.Kind), clean(record.Error)
		record.Model, record.Source = clean(record.Model), clean(record.Source)
		record.BlockedReason = clean(record.BlockedReason)
		record.LimitModels = cleanList(record.LimitModels)
		var resets map[string]time.Time
		for model, reset := range record.LimitResets {
			if key := clean(model); key != model {
				if resets == nil {
					resets = maps.Clone(record.LimitResets)
				}
				delete(resets, model)
				if previous, ok := resets[key]; !ok || reset.After(previous) {
					resets[key] = reset
				}
			}
		}
		if resets != nil {
			record.LimitResets = resets
		}
		if record.Repair != nil {
			repair := *record.Repair
			repair.Action, repair.Output = clean(repair.Action), clean(repair.Output)
			repair.Machine, repair.SessionID, repair.TodoID = clean(repair.Machine), clean(repair.SessionID), clean(repair.TodoID)
			if repair != *record.Repair {
				record.Repair = &repair
			}
		}
		var endpoints []assistantwire.EndpointHealth
		for pos, endpoint := range record.Endpoints {
			endpoint.Protocol = proto.WireProtocol(clean(string(endpoint.Protocol)))
			endpoint.Runtime, endpoint.Launcher = clean(endpoint.Runtime), clean(endpoint.Launcher)
			endpoint.State = assistantwire.LauncherHealthState(clean(string(endpoint.State)))
			endpoint.Kind = assistantwire.LauncherErrorKind(clean(string(endpoint.Kind)))
			endpoint.Error = assistantwire.LauncherErrorText(clean(string(endpoint.Error)))
			endpoint.Model = clean(endpoint.Model)
			if endpoint != record.Endpoints[pos] {
				if endpoints == nil {
					endpoints = slices.Clone(record.Endpoints)
				}
				endpoints[pos] = endpoint
			}
		}
		if endpoints != nil {
			record.Endpoints = endpoints
		}
	}
	for index := range stored.Repairs {
		repair := &stored.Repairs[index]
		repair.Machine, repair.AgentMachine = clean(repair.Machine), clean(repair.AgentMachine)
		repair.SessionID, repair.TodoID = clean(repair.SessionID), clean(repair.TodoID)
		repair.Launchers = cleanList(repair.Launchers)
	}
	for index := range stored.QuotaLimits {
		limit := &stored.QuotaLimits[index]
		limit.Machine, limit.Launcher = clean(limit.Machine), clean(limit.Launcher)
		limit.Scope, limit.Error = clean(limit.Scope), clean(limit.Error)
	}
	for index := range stored.Counted {
		counted := &stored.Counted[index]
		counted.Machine, counted.Session = clean(counted.Machine), clean(counted.Session)
	}
	return changed
}
