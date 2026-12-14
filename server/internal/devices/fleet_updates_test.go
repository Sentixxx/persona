package devices

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/rpc"
)

func fleetQueued(d *Devices, m *Machine) bool {
	d.fleetUpdates.mu.Lock()
	defer d.fleetUpdates.mu.Unlock()
	return d.fleetUpdates.queued[m] != nil
}

func fleetFixture(t *testing.T) (*Devices, *updatingNode, *updatingNode) {
	t.Helper()
	hubNodeBinary(t, "linux", "amd64", "new-build")
	hub, _, first, _ := linkedDeployFixture(t, kindLink)
	_, second := addLinkedDeployNode(t, hub, "second", kindLink)
	expected, err := os.ReadFile(filepath.Join(nodeBinaryDir(), "personad-linux-amd64"))
	if err != nil {
		t.Fatal(err)
	}
	first.expected, second.expected = expected, expected
	return hub, first, second
}

func holdFleetInstall(t *testing.T, node *updatingNode) (<-chan struct{}, context.CancelFunc) {
	t.Helper()
	started := make(chan struct{})
	ctx, release := context.WithCancel(t.Context())
	t.Cleanup(release)
	node.hotCommit = func() {
		close(started)
		<-ctx.Done()
	}
	return started, release
}

func waitFleetInstall(t *testing.T, started <-chan struct{}) {
	t.Helper()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("no installation started")
	}
}

func checkFleetOrder(t *testing.T, waiting *updatingNode, release context.CancelFunc, nodes ...*updatingNode) {
	t.Helper()
	waiting.mu.Lock()
	begun := waiting.begin
	waiting.mu.Unlock()
	if begun != 0 {
		t.Fatalf("second transfer started while the other was installing: %d", begun)
	}
	release()
	for _, node := range nodes {
		machine := node.machine
		eventually(t, 10*time.Second, machine.cfg.ID+" updated", func() bool {
			var record nodeDeployRecord
			found, err := machine.d.opts.Store.Setting(t.Context(), machine.deployRecordKey(), &record)
			return err == nil && found && record.State == "succeeded" && !machine.snapshot().Deploying
		})
		node.mu.Lock()
		commits, begins := node.commits, node.begin
		node.mu.Unlock()
		if commits != 1 || begins != 1 {
			t.Fatalf("%s: begins=%d commits=%d", machine.cfg.ID, begins, commits)
		}
	}
}

func TestComputersBackOnAnOldBuildTogetherAreUpdatedOneByOne(t *testing.T) {
	hub, first, second := fleetFixture(t)
	started, release := holdFleetInstall(t, first)
	first.machine.updateOnConnect(t.Context())
	waitFleetInstall(t, started)
	go second.machine.updateOnConnect(t.Context())
	eventually(t, 10*time.Second, "second queued", func() bool { return fleetQueued(hub, second.machine) })
	second.machine.updateOnConnect(t.Context())
	if second.machine.snapshot().Deploying {
		t.Fatal("both machines updating")
	}
	checkFleetOrder(t, second, release, first, second)
}

func TestComputerIdleAgainWaitsForTheOneUpdating(t *testing.T) {
	hub, first, second := fleetFixture(t)
	first.busySession = true
	started, release := holdFleetInstall(t, second)
	go hub.updateNodes(t.Context())
	waitFleetInstall(t, started)
	if state := first.machine.snapshot(); !state.Deploying || state.DeployPhase != "waiting_idle" {
		t.Fatalf("busy machine phase %s", state.DeployPhase)
	}
	first.mu.Lock()
	first.busySession = false
	first.mu.Unlock()
	eventually(t, 10*time.Second, "idle machine queued again", func() bool { return fleetQueued(hub, first.machine) })
	checkFleetOrder(t, first, release, first, second)
}

func TestQueuedUpdateOnReconnectWaitsForTheOneUpdating(t *testing.T) {
	hub, first, second := fleetFixture(t)
	started, release := holdFleetInstall(t, first)
	first.machine.updateOnConnect(t.Context())
	waitFleetInstall(t, started)
	machine := second.machine
	if err := machine.saveDeployRecord(t.Context(), nodeDeployRecord{Target: hub.hubVersion(), State: "queued"}); err != nil {
		t.Fatal(err)
	}
	oldPeer := rpc.New("old", io.Discard)
	machine.mu.Lock()
	currentPeer := machine.peer
	machine.peer = oldPeer
	machine.mu.Unlock()
	go machine.nodeUpdateConnected(t.Context(), oldPeer, machine.info)
	eventually(t, 10*time.Second, "queued update waiting for its turn", func() bool { return fleetQueued(hub, machine) })
	machine.mu.Lock()
	machine.peer = currentPeer
	machine.mu.Unlock()
	machine.nodeUpdateConnected(t.Context(), currentPeer, machine.info)
	if machine.snapshot().Deploying {
		t.Fatal("resumed beside another machine's update")
	}
	checkFleetOrder(t, second, release, first, second)
}

func TestFleetQueueGoesOnPastAnUpdateThatRunsTooLong(t *testing.T) {
	hub := newTestDevices(t)
	hub.cfg.AutoUpdateNodes = true
	const turnCap = 300 * time.Millisecond
	hub.fleetUpdates.turnCap = turnCap
	hung := newMachine(hub, MachineConfig{ID: "hung", Kind: "ssh", SSHHost: "hung.invalid"})
	next := newMachine(hub, MachineConfig{ID: "next", Kind: "ssh", SSHHost: "next.invalid"})
	hub.addEntry(hung)
	hub.addEntry(next)
	hung.mu.Lock()
	hung.beginDeployLocked("transferring")
	hung.mu.Unlock()
	t.Cleanup(func() {
		hung.mu.Lock()
		hung.endDeployLocked(nil)
		hung.mu.Unlock()
	})
	queued := time.Now()
	started := make(chan time.Time, 1)
	go hub.queueFleetUpdate(next, func(context.Context) { started <- time.Now() })
	select {
	case at := <-started:
		if waited := at.Sub(queued); waited < turnCap {
			t.Fatalf("went after %s, before the cap %s", waited, turnCap)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("still waits for the update past the cap")
	}
	if !hung.snapshot().Deploying {
		t.Fatal("the queue stopped the hung deployment")
	}
}
