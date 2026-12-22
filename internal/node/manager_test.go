package node

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type independentMPS struct {
	starts      []Lease
	stops       []Lease
	clients     []int
	checkErr    error
	clientErr   error
	quitErr     error
	failingSize int
}

func (m *independentMPS) Start(_ context.Context, lease *Lease) error {
	m.starts = append(m.starts, *lease)
	if lease.LimitMiB == m.failingSize {
		return errors.New("injected readiness failure")
	}
	lease.ServerPID = 1234 + len(m.starts)
	lease.ServerBirth = 100
	return nil
}
func (m *independentMPS) Check(context.Context, Lease) error { return m.checkErr }
func (m *independentMPS) Clients(context.Context, Lease) ([]int, error) {
	return m.clients, m.clientErr
}
func (m *independentMPS) PrepareStop(*Lease) error { return nil }

func (m *independentMPS) Stop(_ context.Context, lease Lease) error {
	m.stops = append(m.stops, lease)
	return m.quitErr
}

type independentEvidence struct {
	binding *Binding
	ended   bool
	err     error
}

func (e independentEvidence) Binding(context.Context, Lease) (*Binding, error) {
	return e.binding, e.err
}
func (e independentEvidence) Ended(context.Context, Lease) (bool, error) {
	return e.ended, e.err
}

func newIndependentManager(t *testing.T, fake *independentMPS) (*Manager, Options) {
	t.Helper()
	dir := t.TempDir()
	options := Options{
		StateDir:    filepath.Join(dir, "state"),
		PipeRoot:    filepath.Join(dir, "pipe"),
		LogRoot:     filepath.Join(dir, "log"),
		HookLibrary: filepath.Join(dir, "hook.so"),
		UID:         os.Getuid(),
		GID:         os.Getgid(),
	}
	if err := os.WriteFile(options.HookLibrary, nil, 0644); err != nil {
		t.Fatal(err)
	}
	m, err := Open(options, fake)
	if err != nil {
		t.Fatal(err)
	}
	return m, options
}

func checkIndependentFiles(t *testing.T, lease Lease, want bool) {
	t.Helper()
	for _, name := range []string{lease.Pipe, lease.Directory, lease.Ledger(), lease.Config()} {
		_, err := os.Stat(name)
		if want && err != nil {
			t.Errorf("expected %s to remain: %v", name, err)
		} else if !want && !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected %s removed, status = %v", name, err)
		}
	}
}

const independentResource = "example.test/gpumem"

func TestIndependentLeaseRecoverySafety(t *testing.T) {
	ctx := context.Background()
	fake := &independentMPS{}
	manager, options := newIndependentManager(t, fake)
	if len(fake.starts) != 0 {
		t.Fatal("MPS started on an empty node")
	}
	first, err := manager.Allocate(ctx, Batch{Resource: independentResource, Requests: [][]string{{"mem-03", "mem-01"}}})
	if err != nil || len(first) != 1 {
		t.Fatalf("create initial allocation: %v, %v", first, err)
	}
	lease := first[0]
	ledger, err := os.ReadFile(lease.Ledger())
	if err != nil || len(ledger) != ledgerBytes || binary.LittleEndian.Uint64(ledger[:8]) != 2<<20 {
		t.Fatalf("bad ledger for two MiB: len=%d, err=%v", len(ledger), err)
	}
	manager, err = Open(options, fake)
	if err != nil || len(fake.starts) != 1 {
		t.Fatalf("reserved lease must survive manager restart without another Start: %v", err)
	}
	if err := manager.Check(ctx, independentResource, []string{"mem-01", "mem-03"}); err != nil {
		t.Errorf("existing lease not ready after restart: %v", err)
	}

	binding := &Binding{Namespace: "default", PodName: "job", PodUID: "original", ContainerName: "main"}
	manager.reconcile(ctx, independentEvidence{ended: true})
	checkIndependentFiles(t, lease, true)
	manager.reconcile(ctx, independentEvidence{binding: binding})
	checkIndependentFiles(t, lease, true)
	fake.clients = []int{8888}
	manager.reconcile(ctx, independentEvidence{binding: binding, ended: true})
	checkIndependentFiles(t, lease, true)
	fake.clients = nil
	fake.clientErr = errors.New("MPS status unavailable")
	manager.reconcile(ctx, independentEvidence{binding: binding, ended: true})
	checkIndependentFiles(t, lease, true)
	fake.clientErr = nil
	if len(fake.stops) != 0 {
		t.Fatalf("unsafe cleanup before full evidence: %+v", fake.stops)
	}

	manager.reconcile(ctx, independentEvidence{binding: binding, ended: true})
	checkIndependentFiles(t, lease, false)
	if len(fake.stops) != 1 || fake.stops[0].Generation != lease.Generation {
		t.Fatalf("confirmed old lease not stopped: %+v", fake.stops)
	}
	second, err := manager.Allocate(ctx, Batch{Resource: independentResource, Requests: [][]string{{"mem-01", "mem-03"}}})
	if err != nil || len(second) != 1 || second[0].Generation == lease.Generation {
		t.Fatalf("allocation after confirmed cleanup didn't create a new generation: %v, %v", second, err)
	}
}

func TestIndependentBatchRollback(t *testing.T) {
	ctx := context.Background()
	fake := &independentMPS{failingSize: 3}
	manager, _ := newIndependentManager(t, fake)
	prior, err := manager.Allocate(ctx, Batch{Resource: independentResource, Requests: [][]string{{"mem-01"}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Allocate(ctx, Batch{Resource: independentResource, Requests: [][]string{{"mem-02", "mem-03"}, {"mem-04", "mem-05", "mem-06"}}}); err == nil {
		t.Fatal("batch succeeded even though the second MPS server failed")
	}
	if len(fake.starts) != 3 || len(fake.stops) != 2 {
		t.Fatalf("incomplete rollback: starts %d stops %d", len(fake.starts), len(fake.stops))
	}
	checkIndependentFiles(t, prior[0], true)
	for _, gone := range fake.stops {
		checkIndependentFiles(t, gone, false)
	}
	retry, err := manager.Allocate(ctx, Batch{Resource: independentResource, Requests: [][]string{{"mem-02", "mem-03"}}})
	if err != nil || len(retry) != 1 {
		t.Fatalf("failed request still occupies IDs: %v, %v", retry, err)
	}
}

func TestRecoveredLeaseWithoutServerIdentityRejectsPreStart(t *testing.T) {
	ctx := context.Background()
	fake := &independentMPS{}
	manager, options := newIndependentManager(t, fake)
	leases, err := manager.Allocate(ctx, Batch{Resource: independentResource, Requests: [][]string{{"mem-01"}}})
	if err != nil {
		t.Fatal(err)
	}
	lease := leases[0]
	before, err := os.Stat(lease.Ledger())
	if err != nil {
		t.Fatal(err)
	}
	lease.ServerBirth = 0
	manager.leases[lease.Generation] = lease
	if err := storeJSON(manager.journal(), manager.leases); err != nil {
		t.Fatal(err)
	}

	manager, err = Open(options, fake)
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Check(ctx, independentResource, lease.IDs); err == nil {
		t.Fatal("PreStart accepted a recovered lease without a Server birth")
	}
	if _, err := manager.Allocate(ctx, Batch{Resource: independentResource, Requests: [][]string{lease.IDs}}); err == nil {
		t.Fatal("unverified lease device IDs could be reallocated")
	}
	after, err := os.Stat(lease.Ledger())
	if err != nil || !os.SameFile(before, after) || len(fake.starts) != 1 {
		t.Fatalf("old ledger replaced or Server restarted: starts=%d, err=%v", len(fake.starts), err)
	}
	if got := manager.UnhealthyIDs(independentResource); !slices.Equal(got, []string{"mem-01"}) {
		t.Fatalf("unhealthy IDs after unverified recovery = %v, want [mem-01]", got)
	}
}

func TestQuarantinedLeaseUnhealthyIDsLifecycle(t *testing.T) {
	ctx := context.Background()
	fake := &independentMPS{}
	manager, options := newIndependentManager(t, fake)

	leases, err := manager.Allocate(ctx, Batch{
		Resource: independentResource,
		Requests: [][]string{{"mem-03", "mem-01"}, {"mem-02"}},
	})
	if err != nil || len(leases) != 2 {
		t.Fatalf("allocate: %v, %v", leases, err)
	}
	if got := manager.UnhealthyIDs(independentResource); len(got) != 0 {
		t.Fatalf("healthy active leases must not be unhealthy: %v", got)
	}

	// Simulate node/Manager restart where the MPS server for all leases is dead.
	fake.checkErr = errors.New("MPS server dead")
	manager, err = Open(options, fake)
	if err != nil {
		t.Fatal(err)
	}
	if got := manager.UnhealthyIDs(independentResource); !slices.Equal(got, []string{"mem-01", "mem-02", "mem-03"}) {
		t.Fatalf("unhealthy IDs after dead-server recovery = %v, want [mem-01 mem-02 mem-03]", got)
	}
	if got := manager.UnhealthyIDs("other.test/gpumem"); len(got) != 0 {
		t.Fatalf("unhealthy IDs for unrelated resource = %v, want empty", got)
	}

	// Unbound lease recovers when MPS check succeeds again.
	fake.checkErr = nil
	manager.reconcile(ctx, independentEvidence{})
	if got := manager.UnhealthyIDs(independentResource); len(got) != 0 {
		t.Fatalf("recovered healthy leases should clear unhealthy IDs: %v", got)
	}

	// Ended pod with active MPS clients persists draining state and stays unhealthy
	// across PreStart Check, transient Ended API errors, and Manager restarts.
	binding := &Binding{Namespace: "default", PodName: "job", PodUID: "uid-1", ContainerName: "main"}
	fake.clients = []int{7777}
	manager.reconcile(ctx, independentEvidence{binding: binding, ended: true})
	if got := manager.UnhealthyIDs(independentResource); !slices.Equal(got, []string{"mem-01", "mem-02", "mem-03"}) {
		t.Fatalf("draining ended leases should be unhealthy: %v", got)
	}
	if len(fake.stops) != 0 {
		t.Fatalf("draining leases must not be stopped while clients remain: %+v", fake.stops)
	}
	// 1) PreStart Check must reject draining lease and keep it unhealthy.
	if err := manager.Check(ctx, independentResource, leases[0].IDs); err == nil {
		t.Fatal("Check accepted a draining lease")
	}
	if got := manager.UnhealthyIDs(independentResource); !slices.Equal(got, []string{"mem-01", "mem-02", "mem-03"}) {
		t.Fatalf("Check cleared draining unhealthy IDs: %v", got)
	}
	// 2) Next reconcile with Ended API error must keep draining lease unhealthy and not stop it.
	manager.reconcile(ctx, independentEvidence{binding: binding, err: errors.New("apiserver timeout")})
	if got := manager.UnhealthyIDs(independentResource); !slices.Equal(got, []string{"mem-01", "mem-02", "mem-03"}) {
		t.Fatalf("Ended API error cleared draining unhealthy IDs: %v", got)
	}
	if len(fake.stops) != 0 {
		t.Fatalf("Ended API error triggered premature stop: %+v", fake.stops)
	}
	// 3) Reopening Manager must preserve draining state and keep IDs unhealthy.
	manager, err = Open(options, fake)
	if err != nil {
		t.Fatal(err)
	}
	if got := manager.UnhealthyIDs(independentResource); !slices.Equal(got, []string{"mem-01", "mem-02", "mem-03"}) {
		t.Fatalf("Manager restart lost draining unhealthy IDs: %v", got)
	}
	if err := manager.Check(ctx, independentResource, leases[0].IDs); err == nil {
		t.Fatal("Check accepted draining lease after Manager restart")
	}

	// Failed cleanup (retiring status) keeps IDs unhealthy until Stop succeeds.
	fake.clients = nil
	fake.quitErr = errors.New("quit failed")
	manager.reconcile(ctx, independentEvidence{binding: binding, ended: true})
	if got := manager.UnhealthyIDs(independentResource); !slices.Equal(got, []string{"mem-01", "mem-02", "mem-03"}) {
		t.Fatalf("retiring leases with failed stop should stay unhealthy: %v", got)
	}

	// Once Stop succeeds and leases are removed, IDs become healthy again.
	fake.quitErr = nil
	manager.reconcile(ctx, independentEvidence{binding: binding, ended: true})
	if got := manager.UnhealthyIDs(independentResource); len(got) != 0 {
		t.Fatalf("cleaned leases should clear unhealthy IDs: %v", got)
	}
}

type slowCheckMPS struct {
	independentMPS
	slowGeneration string
	slowDelay      time.Duration
	checked        []string
}

func (m *slowCheckMPS) Check(ctx context.Context, lease Lease) error {
	m.checked = append(m.checked, lease.Generation)
	if lease.Generation == m.slowGeneration {
		select {
		case <-time.After(m.slowDelay):
			return errors.New("slow server failed")
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return m.checkErr
}

func TestReconcileBudgetIsolatesSlowLeaseAndRotatesCursor(t *testing.T) {
	ctx := context.Background()
	fake := &slowCheckMPS{}
	manager, _ := newIndependentManager(t, &fake.independentMPS)
	manager.mps = fake
	manager.reconcileBudget = 90 * time.Millisecond
	manager.leaseCheckTimeout = 45 * time.Millisecond

	leases, err := manager.Allocate(ctx, Batch{
		Resource: independentResource,
		Requests: [][]string{{"mem-01"}, {"mem-02"}, {"mem-03"}},
	})
	if err != nil || len(leases) != 3 {
		t.Fatalf("allocate: %v, %v", leases, err)
	}
	ordered := manager.orderedGenerations()
	// Make the first lease slow so it exhausts its own per-lease timeout (45ms)
	// while the other two healthy leases must NOT be falsely quarantined.
	fake.slowGeneration = ordered[0]
	fake.slowDelay = 200 * time.Millisecond

	manager.reconcile(ctx, independentEvidence{})

	slowLease := manager.leases[ordered[0]]
	if got := manager.UnhealthyIDs(independentResource); !slices.Equal(got, slowLease.IDs) {
		t.Fatalf("only slow lease %v should be unhealthy, got %v", slowLease.IDs, got)
	}

	// Next round when the slow lease recovers must visit all leases without starvation.
	fake.slowGeneration = ""
	fake.checked = nil
	manager.reconcile(ctx, independentEvidence{})
	if got := manager.UnhealthyIDs(independentResource); len(got) != 0 {
		t.Fatalf("all leases should be healthy after recovery, got %v", got)
	}
	for _, gen := range ordered {
		if !slices.Contains(fake.checked, gen) {
			t.Fatalf("lease %s was not checked in follow-up reconcile: checked=%v", gen, fake.checked)
		}
	}
}
