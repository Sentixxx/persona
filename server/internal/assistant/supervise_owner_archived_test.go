package assistant

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// archivedOwnerDeliveryTask leaves a judged read-only result turn on disk while
// removing its worker from the machine's current live inventory. The original
// conversation has an open cardless supervision round carrying no result-turn id.
func archivedOwnerDeliveryTask(t *testing.T, online bool) (*Service, *fakeHub, *fleetDevs, Todo, time.Time) {
	t.Helper()
	s, f, todo, at := ownerDeliveryTask(t, nil)
	devs := archiveOwnerDeliveryWorker(s, online)
	ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))
	return s, f, devs, todo, at
}

func archiveOwnerDeliveryWorker(s *Service, online bool) *fleetDevs {
	devs := newFleetDevs()
	worker := devs.add("box", "Worker")
	worker.connected = time.Now().UTC().Add(-time.Minute)
	worker.away = !online
	worker.call = func(method string, _ json.RawMessage) (any, error) {
		if method == DeviceSessionsList {
			return map[string]any{"sessions": []proto.Session{}}, nil
		}
		return map[string]any{}, nil
	}
	hub := devs.add("server", "Hub")
	hub.connected = time.Now().UTC().Add(-time.Minute)
	devs.setSessions("server", []proto.Session{{
		MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusIdle,
	}})
	s.devs = devs
	return devs
}

func archivedOwnerAliasRow(agent TodoAgent, session string) proto.Session {
	row := proto.Session{
		MachineID: agent.MachineID, SessionID: session, Agent: "agy", PaneID: session + "-pane",
		Status: proto.StatusWorking, State: proto.StateWorking, Starting: true,
	}
	row.SetAliases([]string{agent.SessionID})
	return row
}

func TestOwnerResultArchivedAgent(t *testing.T) {
	t.Run("closed transcript accepts in cardless original supervision round", func(t *testing.T) {
		s, _, _, todo, at := archivedOwnerDeliveryTask(t, true)
		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"note":    investigationAnswer,
		}))
		if err != nil {
			t.Fatalf("the independently proven archived result must accept: %v", err)
		}
		assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
		assertOwnerResultNotice(t, s, todo, at)
	})

	t.Run("closed transcript after compaction accepts", func(t *testing.T) {
		s, f, todo, at := ownerDeliveryTask(t, nil)
		installCompactTailPoison(t, s, f, todo, at, compactMetaTail(at)...)
		archiveOwnerDeliveryWorker(s, true)
		ownerDeliveryHistory(f, todo.Origin, ownerDeliveryInput(at.Add(time.Nanosecond), true))

		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"reason":  investigationAnswer,
		}))
		if err != nil {
			t.Fatalf("an archived worker with only a compaction tail must accept: %v", err)
		}
		assertOwnerResultClosed(t, s, todo.ID, assistantwire.TodoPhaseDone)
		assertOwnerResultNotice(t, s, todo, at)
	})

	t.Run("alias-only live worker is not archived", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		devs.setSessions(agent.MachineID, []proto.Session{archivedOwnerAliasRow(agent, "pane-alias-live")})
		if physicalSessionUnlisted(devs, agent.MachineID, agent.SessionID) {
			t.Fatal("an alias-only live row must not count as an unlisted archived session")
		}
		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"note":    investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})

	t.Run("live probe rediscovering alias refuses", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		row := archivedOwnerAliasRow(agent, "pane-alias-probe")
		devs.mu.Lock()
		devs.machines[agent.MachineID].call = func(method string, _ json.RawMessage) (any, error) {
			if method == DeviceSessionsList {
				return map[string]any{"sessions": []proto.Session{row}}, nil
			}
			return map[string]any{}, nil
		}
		devs.mu.Unlock()

		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"note":    investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})

	t.Run("alias fork refuses", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		rows := []proto.Session{
			archivedOwnerAliasRow(agent, "pane-alias-fork-a"),
			archivedOwnerAliasRow(agent, "pane-alias-fork-b"),
		}
		devs.setSessions(agent.MachineID, rows)
		devs.mu.Lock()
		devs.machines[agent.MachineID].call = func(method string, _ json.RawMessage) (any, error) {
			if method == DeviceSessionsList {
				return map[string]any{"sessions": rows}, nil
			}
			return map[string]any{}, nil
		}
		devs.mu.Unlock()

		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"note":    investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})

	t.Run("alias reappearing before commit refuses final guard", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		delivery := s.ownerResultDelivery(t.Context(), todo.Origin, todo, conclusionInput{Note: investigationAnswer})
		if delivery == nil || delivery.messageID() == "" {
			t.Fatal("the archived worker must establish its delivery proof before the final guard")
		}
		agent := todo.Agents[0]
		devs.setSessions(agent.MachineID, []proto.Session{archivedOwnerAliasRow(agent, "pane-alias-commit")})
		if delivery.current(s, todoNow(s, todo.ID)) {
			t.Fatal("the final guard accepted after a live pane reappeared through its alias")
		}
	})

	t.Run("live probe rediscovering session refuses", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		devs.mu.Lock()
		devs.machines[agent.MachineID].call = func(method string, _ json.RawMessage) (any, error) {
			if method == DeviceSessionsList {
				return map[string]any{"sessions": []proto.Session{{
					MachineID: agent.MachineID, SessionID: agent.SessionID, Agent: "claude",
					Status: proto.StatusWorking, State: proto.StateWorking,
				}}}, nil
			}
			return map[string]any{}, nil
		}
		devs.mu.Unlock()

		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"note":    investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})

	t.Run("offline machine refuses", func(t *testing.T) {
		s, _, _, todo, _ := archivedOwnerDeliveryTask(t, false)
		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"note":    investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})

	t.Run("open transcript refuses", func(t *testing.T) {
		s, f, _, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		f.mu.Lock()
		items := slices.Clone(f.sentItems[agent.SessionID])
		f.mu.Unlock()
		if len(items) < 3 {
			t.Fatalf("worker fixture has no complete result turn: %+v", items)
		}
		ownerDeliveryHistory(f, agent.SessionID, items[:len(items)-1]...)

		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"note":    investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})

	t.Run("pending interaction refuses", func(t *testing.T) {
		s, _, _, todo, _ := archivedOwnerDeliveryTask(t, true)
		agent := todo.Agents[0]
		putPending(s, &pending{ix: proto.Interaction{
			ID: "archived-worker-pending", MachineID: agent.MachineID, SessionID: agent.SessionID,
			Kind: proto.IxPermission, ToolName: "Read", CreatedAt: time.Now().UTC(),
		}})

		_, err := s.runTool(t.Context(), "server", todo.Origin, "task_review", reviewRaw(t, todo.ID, map[string]any{
			"verdict": reviewAccepted,
			"note":    investigationAnswer,
		}))
		assertOwnerResultRefused(t, s, todo.ID, err)
	})

	t.Run("session reappearing before commit refuses final guard", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		delivery := s.ownerResultDelivery(t.Context(), todo.Origin, todo, conclusionInput{Note: investigationAnswer})
		if delivery == nil || delivery.messageID() == "" {
			t.Fatal("the archived worker must establish its delivery proof before the final guard")
		}
		agent := todo.Agents[0]
		devs.setSessions(agent.MachineID, []proto.Session{{
			MachineID: agent.MachineID, SessionID: agent.SessionID, Agent: "claude",
			Status: proto.StatusWorking, State: proto.StateWorking, Starting: true,
		}})
		if delivery.current(s, todoNow(s, todo.ID)) {
			t.Fatal("the final guard accepted after the archived session reappeared and started")
		}
	})

	t.Run("machine disconnecting before commit refuses final guard", func(t *testing.T) {
		s, _, devs, todo, _ := archivedOwnerDeliveryTask(t, true)
		delivery := s.ownerResultDelivery(t.Context(), todo.Origin, todo, conclusionInput{Note: investigationAnswer})
		if delivery == nil || delivery.messageID() == "" {
			t.Fatal("the archived worker must establish its delivery proof before the final guard")
		}
		devs.mu.Lock()
		devs.machines[todo.Agents[0].MachineID].away = true
		devs.mu.Unlock()
		if delivery.current(s, todoNow(s, todo.ID)) {
			t.Fatal("the final guard accepted after the archived worker's machine disconnected")
		}
	})
}
