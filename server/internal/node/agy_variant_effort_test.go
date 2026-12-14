package node

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyPaneModelEffortParity(t *testing.T) {
	t.Run("start and resume", func(t *testing.T) {
		withAgyCatalog(t, nil)
		node, home := testNode(t)
		node.runtimes = newRuntimeRegistry()
		catalog, _ := fakeAgyModels(t, home)
		writeFile(t, catalog, strings.Join([]string{
			"example-medium\tExample (Medium)",
			"example-high\tExample (High)",
			"example-xhigh\tExample (XHigh)",
			"solo-max\tSolo Max",
			"plain-model\tPlain Model",
		}, "\n")+"\n")
		ctx := withStartHost(t.Context(), proto.EngineHerdr)
		for _, sample := range []struct{ model, effort, want string }{
			{"solo-max", "high", "solo-max"},
			{"example-medium[1m]", "high", "example-high[1m]"},
			{"example", "high", "example-high"},
			{"Example-Medium", "HIGH", "example-high"},
			{"plain-model", "high", "plain-model"},
		} {
			got, err := node.agyPaneStartModel(ctx, agyAgent, sample.model, sample.effort)
			if err != nil || got != sample.want {
				t.Fatalf("start %+v: got (%q, %v)", sample, got, err)
			}
			spec := agentLaunch{Agent: agyAgent, Launcher: agyAgent, Model: sample.model, Effort: sample.effort, AgyConversation: startID}
			argv, ok := node.agentResumeArgv(spec, startID)
			if !ok || !strings.Contains(argv[1], "--model "+dquote(sample.want)+" --effort "+dquote(sample.effort)) {
				t.Fatalf("resume %+v: got %q", sample, argv)
			}
		}
		for _, sample := range []struct{ model, effort string }{{"example", "max"}, {"missing-medium", "high"}} {
			if _, err := node.agyPaneStartModel(ctx, agyAgent, sample.model, sample.effort); err == nil ||
				!strings.Contains(err.Error(), `does not offer effort "`+sample.effort+`"`) {
				t.Fatalf("expected unavailable effort for %+v, got %v", sample, err)
			}
		}
	})

	t.Run("live effort switch keeps a lone model", func(t *testing.T) {
		t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
		withFastModelLook(t)
		node, fake, home := herdrNode(t)
		seedAgents(t, node, fake, agyTestAgent(agyTestPane, home, agyTestID))
		agyTestFile(t, node.agyDataRoot(), agyTestID, "{\"type\":\"USER_INPUT\",\"content\":\"hi\"}\n")
		node.noteWorkAgent(context.Background(), node.hosts.Get(host.Herdr).(*herdrHost), agyTestPane, agyTestRow, home, agyAgent, agyAgent, "solo-max", "high", agyStartMode(""))
		node.runtimes = newRuntimeRegistry()
		conn := node.runtimes.add(nil)
		conn.mu.Lock()
		conn.hello = runtimeHello{Runtime: agyRuntimeID, Agent: agyAgent, Launchers: []runtimeLauncher{{
			Name: agyAgent, Agent: agyAgent, Models: []proto.AgentModel{
				{ID: "solo-max", Name: "Solo Max", Efforts: []string{"low", "high"}, DefaultEffort: "high"},
			},
		}}}
		conn.hello.Caps.Start = true
		conn.ready = true
		conn.mu.Unlock()
		node.runtimes.setSessions(conn, normalizeRuntimeSessions(conn, []proto.Session{{
			SessionID: agyAgent + "-" + agyTestID, Cwd: home, Model: "solo-max", Status: proto.StatusIdle,
		}}))
		fake.setScreens(agyTestPane, agySwitchIdleScreen, agySwitchIdleScreen)
		fake.after(func(call herdrCall) {
			if call.Method == "agent.prompt" && call.Params["text"] == "/effort low" {
				screen := "> /effort\n  ⎿  Effort set to low\n" + agySwitchIdleScreen
				fake.setScreens(agyTestPane, screen, screen)
			}
		})
		if _, err := request(t, node, "session.modes", map[string]any{"session_id": agyTestRow, "effort": "low"}); err != nil {
			t.Fatalf("effort-only switch on solo-max: %v", err)
		}
		row := byID(listSessions(t, node))[agyTestRow]
		if row.Model != "solo-max" || row.Effort != "low" {
			t.Fatalf("after effort switch on solo-max: model=%q effort=%q, want solo-max / low", row.Model, row.Effort)
		}
	})
}
