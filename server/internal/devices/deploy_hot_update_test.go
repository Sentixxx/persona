package devices

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestLinkedDeployHotUpdate(t *testing.T) {
	for _, complete := range []bool{true, false} {
		name := "complete"
		if !complete {
			name = "incomplete"
		}
		t.Run(name, func(t *testing.T) {
			withShortDrainTimers(t, 150*time.Millisecond, 10*time.Millisecond, time.Second, time.Second)
			h, m, n, bin := linkedDeployFixture(t, kindLink)
			h.opts.Store = newMemStore()
			makeDrainCapable(m)
			m.mu.Lock()
			m.info.Capabilities = append(m.info.Capabilities, nodeproto.NodeHotUpdate)
			m.info.Instance = &proto.NodeInstance{ID: "before", PID: 10, StartedAt: time.Now()}
			m.info.Runners = []proto.NodeRunner{{Session: "conversation", RunnerVersion: "old-build"}}
			m.mu.Unlock()
			n.busySession = true // An accidental idle poll would prevent this deployment from reaching commit.
			n.hotCommit = func() {
				m.mu.Lock()
				defer m.mu.Unlock()
				m.info.Instance = &proto.NodeInstance{ID: "after", PID: 10, StartedAt: time.Now()}
				before, attached := 1, 0
				if complete {
					attached = 1
				}
				m.info.RunnersBefore, m.info.RunnersReattached = &before, &attached
				if m.deployPhase != "switching" {
					t.Errorf("commit phase = %q", m.deployPhase)
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
			err := m.performRPCDeployment(ctx, bin, &record)
			if (err == nil) != complete {
				t.Fatalf("complete=%v err=%v", complete, err)
			}
			n.mu.Lock()
			defer n.mu.Unlock()
			if complete && n.confirms != 1 || !complete && n.confirms != 0 {
				t.Fatalf("confirms=%d", n.confirms)
			}
			if !record.HotUpdate || record.RunnersBefore != 1 || record.PreviousInstance != "before" {
				t.Fatalf("record=%+v", record)
			}
		})
	}
}

func TestHotUpdateConfirmationEvidence(t *testing.T) {
	before, attached := 2, 2
	good := proto.NodeInfo{Protocol: nodeproto.Version, Capabilities: []string{nodeproto.NodeHotUpdate}, Instance: &proto.NodeInstance{ID: "new", PID: 1, StartedAt: time.Now()}, RunnersBefore: &before, RunnersReattached: &attached}
	record := nodeDeployRecord{HotUpdate: true, PreviousInstance: "old", RunnersBefore: 2}
	if !hotUpdateReady(good, &record) {
		t.Fatal("complete handover refused")
	}
	for _, mutate := range []func(*proto.NodeInfo){
		func(i *proto.NodeInfo) { i.RunnersBefore = nil },
		func(i *proto.NodeInfo) { i.RunnersReattached = nil },
		func(i *proto.NodeInfo) { v := 1; i.RunnersReattached = &v },
		func(i *proto.NodeInfo) { i.Instance = nil },
		func(i *proto.NodeInfo) { i.Instance = &proto.NodeInstance{ID: "old", PID: 1, StartedAt: time.Now()} },
		func(i *proto.NodeInfo) { i.Capabilities = nil },
		func(i *proto.NodeInfo) { v := -1; i.RunnersBefore = &v; i.RunnersReattached = &v },
	} {
		i := good
		mutate(&i)
		if hotUpdateReady(i, &record) {
			t.Fatalf("accepted incomplete evidence: %+v", i)
		}
	}
	if !hotUpdateReady(proto.NodeInfo{}, nil) {
		t.Fatal("legacy behavior changed")
	}
	zero := 0
	good.RunnersBefore = &zero
	good.RunnersReattached = &zero
	if !hotUpdateReady(good, nil) {
		t.Fatal("explicit zero refused")
	}
	if hotUpdateReady(good, &record) {
		t.Fatal("lost pre-transfer runners accepted")
	}
}

func TestLegacyRunnerCount(t *testing.T) {
	info := proto.NodeInfo{Version: "new", Runners: []proto.NodeRunner{{Session: "old", RunnerVersion: "old"}, {Session: "old", RunnerVersion: "old"}, {Session: "current", RunnerVersion: "new"}, {Session: "unknown"}}}
	if legacyRunnerCount(info, true) != 1 || legacyRunnerCount(info, false) != 0 {
		t.Fatal("wrong conversation count")
	}
}

func TestHotUpdateReconnectCannotDowngradeConfirmation(t *testing.T) {
	h, m, n, _ := linkedDeployFixture(t, kindLink)
	h.opts.Store = newMemStore()
	record := nodeDeployRecord{Target: h.hubVersion(), State: "failed", Phase: "switching", HotUpdate: true, PreviousInstance: "before", RunnersBefore: 1}
	if err := m.saveDeployRecord(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.info.Version = h.hubVersion()
	info := m.info
	peer := m.peer
	m.mu.Unlock()
	// The replacement has omitted the capability. Even the legacy reconnect path
	// must leave the watchdog armed for this persisted hot-update transaction.
	m.nodeUpdateConnected(t.Context(), peer, info)
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.confirms != 0 {
		t.Fatalf("downgraded replacement confirmed %d times", n.confirms)
	}
}

func TestLinkedDeployHotUpdateEventuallyReattaches(t *testing.T) {
	withShortDrainTimers(t, time.Second, 10*time.Millisecond, time.Second, time.Second)
	h, m, n, bin := linkedDeployFixture(t, kindLink)
	h.opts.Store = newMemStore()
	makeDrainCapable(m)
	m.mu.Lock()
	m.info.Capabilities = append(m.info.Capabilities, nodeproto.NodeHotUpdate)
	m.info.Instance = &proto.NodeInstance{ID: "before", PID: 10, StartedAt: time.Now()}
	m.info.Runners = []proto.NodeRunner{{Session: "conversation", RunnerVersion: "old-build"}}
	m.mu.Unlock()
	n.busySession = true
	n.hotCommit = func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.info.Instance = &proto.NodeInstance{ID: "after", PID: 10, StartedAt: time.Now()}
		before, attached := 1, 0
		m.info.RunnersBefore, m.info.RunnersReattached = &before, &attached
	}
	n.hotInfo = func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		attached := 1
		m.info.RunnersReattached = &attached
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	record := nodeDeployRecord{Target: h.hubVersion(), State: "queued"}
	if err := m.performRPCDeployment(ctx, bin, &record); err != nil {
		t.Fatal(err)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.infoCalls == 0 || n.confirms != 1 {
		t.Fatalf("queries=%d confirms=%d", n.infoCalls, n.confirms)
	}
}
