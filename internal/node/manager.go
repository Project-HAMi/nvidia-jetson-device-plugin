package node

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

type allocation struct {
	done   chan struct{}
	leases []Lease
	err    error
}

const (
	recoveryBudget        = 5 * time.Second
	recoveryLeaseTimeout  = 2 * time.Second
	reconcileLeaseTimeout = 3 * time.Second
)

type Manager struct {
	options Options
	mps     MPS

	flightMu sync.Mutex
	flights  map[string]*allocation

	mu                  sync.Mutex
	leases              map[string]Lease
	unhealthy           map[string]bool
	reconcileCursor     string
	reconcileBudget     time.Duration
	leaseCheckTimeout   time.Duration
	trigger             chan struct{}
	slotWatcher         *slotWatcher
	verifiedMPSPlatform bool
}

func Open(options Options, mps MPS) (*Manager, error) {
	if options.HeartbeatTimeout <= 0 {
		options.HeartbeatTimeout = DefaultHeartbeatTimeout
	}
	for _, path := range []string{options.StateDir, options.PipeRoot, options.LogRoot} {
		if !filepath.IsAbs(path) || filepath.Clean(path) == "/" {
			return nil, fmt.Errorf("expected an absolute directory other than /: %q", path)
		}
		if err := os.MkdirAll(path, 0755); err != nil {
			return nil, err
		}
	}
	m := &Manager{
		options:             options,
		mps:                 mps,
		leases:              make(map[string]Lease),
		unhealthy:           make(map[string]bool),
		reconcileBudget:     CleanupTimeout,
		leaseCheckTimeout:   reconcileLeaseTimeout,
		trigger:             make(chan struct{}, 1),
		flights:             make(map[string]*allocation),
		verifiedMPSPlatform: verifiedMPSPlatform(),
	}
	data, err := os.ReadFile(m.journal())
	if errors.Is(err, os.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &m.leases); err != nil || m.leases == nil {
		return nil, fmt.Errorf("invalid lease journal %s", m.journal())
	}
	for generation, lease := range m.leases {
		if generation != lease.Generation || !validGeneration(generation) ||
			lease.Pipe != filepath.Join(options.PipeRoot, generation) ||
			lease.Log != filepath.Join(options.LogRoot, generation) ||
			lease.Directory != filepath.Join(options.StateDir, generation) {
			return nil, fmt.Errorf("invalid paths for lease %s", generation)
		}
	}
	recoverCtx, cancel := context.WithTimeout(context.Background(), recoveryBudget)
	defer cancel()
	for _, generation := range m.orderedGenerations() {
		lease := m.leases[generation]
		if lease.Status != leaseReserved {
			m.unhealthy[generation] = true
			if lease.Status == leaseDraining {
				m.revokeConfirmations(lease)
			}
			continue
		}
		m.revokeConfirmations(lease)
		if recoverCtx.Err() != nil {
			// Cold-start budget exhausted before checking: keep conservatively unhealthy
			// until a subsequent reconcile verifies this lease.
			m.unhealthy[generation] = true
			continue
		}
		leaseCtx, leaseCancel := context.WithTimeout(recoverCtx, recoveryLeaseTimeout)
		err := m.verifyLeaseReady(leaseCtx, lease)
		leaseCancel()
		if err != nil {
			m.unhealthy[generation] = true
		}
	}
	return m, nil
}

func validGeneration(generation string) bool {
	bytes, err := hex.DecodeString(generation)
	return err == nil && len(bytes) == 12
}

const leaseJournal = "leases.json"

func (m *Manager) journal() string { return filepath.Join(m.options.StateDir, leaseJournal) }

func (m *Manager) Allocate(ctx context.Context, batch Batch) ([]Lease, error) {
	request := Batch{Resource: batch.Resource, Requests: make([][]string, len(batch.Requests))}
	for i, ids := range batch.Requests {
		request.Requests[i] = slices.Clone(ids)
		slices.Sort(request.Requests[i])
	}
	key, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	m.flightMu.Lock()
	if existing := m.flights[string(key)]; existing != nil {
		m.flightMu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-existing.done:
			return existing.leases, existing.err
		}
	}
	pending := &allocation{done: make(chan struct{})}
	m.flights[string(key)] = pending
	m.flightMu.Unlock()

	pending.leases, pending.err = m.allocate(ctx, request)
	m.flightMu.Lock()
	delete(m.flights, string(key))
	close(pending.done)
	m.flightMu.Unlock()
	return pending.leases, pending.err
}

func (m *Manager) allocate(ctx context.Context, batch Batch) ([]Lease, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if batch.Resource == "" || len(batch.Requests) == 0 {
		return nil, errors.New("empty resource or allocation")
	}
	if m.options.MaxServers > 0 && len(m.leases)+len(batch.Requests) > m.options.MaxServers {
		return nil, errors.New("MPS server limit reached")
	}
	occupied := make(map[string]bool)
	for _, lease := range m.leases {
		for _, id := range lease.IDs {
			occupied[id] = true
		}
	}
	created := make([]Lease, 0, len(batch.Requests))
	for _, ids := range batch.Requests {
		if len(ids) == 0 {
			return nil, errors.New("empty device list")
		}
		sorted := slices.Clone(ids)
		slices.Sort(sorted)
		for _, id := range sorted {
			if id == "" || occupied[id] {
				return nil, fmt.Errorf("device %q already reserved or invalid", id)
			}
			occupied[id] = true
		}
		var random [12]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, err
		}
		generation := hex.EncodeToString(random[:])
		created = append(created, Lease{
			Generation: generation, Resource: batch.Resource, IDs: sorted, LimitMiB: len(sorted),
			Pipe:      filepath.Join(m.options.PipeRoot, generation),
			Log:       filepath.Join(m.options.LogRoot, generation),
			Directory: filepath.Join(m.options.StateDir, generation),
			Status:    leaseCreating, DaemonLaunch: daemonNotStarted,
		})
	}
	for _, lease := range created {
		m.leases[lease.Generation] = lease
	}
	if err := storeJSON(m.journal(), m.leases); err != nil {
		return nil, err
	}
	for i, lease := range created {
		if err := m.initialize(lease); err != nil {
			return nil, errors.Join(err, m.rollback(created))
		}
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(err, m.rollback(created))
		}
		// The daemon may outlive both the command and the Manager. Record the
		// attempt before launching so recovery will wait for its identity.
		lease.DaemonLaunch = daemonStarting
		if err := m.persistLease(lease); err != nil {
			return nil, errors.Join(err, m.rollback(created))
		}
		err := m.mps.Start(ctx, &lease)
		created[i] = lease // Cleanup also needs the identities from a partial start.
		if err != nil {
			return nil, errors.Join(err, m.rollback(created))
		}
		if lease.ServerPID <= 0 || lease.ServerBirth == 0 {
			return nil, errors.Join(errors.New("cannot reserve MPS lease without a verified server identity"), m.rollback(created))
		}
		lease.Status = leaseReserved
		m.watchSlots(lease)
		created[i] = lease
	}
	for _, lease := range created {
		m.leases[lease.Generation] = lease
	}
	if err := storeJSON(m.journal(), m.leases); err != nil {
		// The journal may have reached disk. Keep the leases for reconciliation.
		return nil, err
	}
	return created, nil
}

func (m *Manager) initialize(lease Lease) error {
	for _, path := range []string{lease.Pipe, lease.Log, lease.Directory} {
		if err := os.Mkdir(path, 0755); err != nil {
			return err
		}
		if err := os.Chown(path, m.options.UID, m.options.GID); err != nil {
			return err
		}
	}
	data := make([]byte, ledgerBytes)
	binary.LittleEndian.PutUint64(data[0:8], uint64(lease.LimitMiB)*bytesPerMiB)
	binary.LittleEndian.PutUint64(data[8:16], ledgerVersion)
	bootID, namespace := confirmationClockDomain()
	copy(data[confirmationBootOffset:confirmationNSOffset], bootID[:])
	binary.LittleEndian.PutUint64(data[confirmationNSOffset:confirmationTimesOffset], namespace)
	if err := os.WriteFile(lease.Ledger(), data, 0600); err != nil {
		return err
	}
	if err := os.Chown(lease.Ledger(), m.options.UID, m.options.GID); err != nil {
		return err
	}
	if err := storeJSON(lease.Config(), struct {
		Generation string `json:"generation"`
		LimitMiB   int    `json:"limitMiB"`
	}{lease.Generation, lease.LimitMiB}); err != nil {
		return err
	}
	return os.Chown(lease.Config(), m.options.UID, m.options.GID)
}

func (m *Manager) rollback(leases []Lease) error {
	var result error
	for _, lease := range leases {
		result = errors.Join(result, m.remove(lease))
	}
	return result
}

func (m *Manager) persistLease(lease Lease) error {
	m.leases[lease.Generation] = lease
	return storeJSON(m.journal(), m.leases)
}

func (m *Manager) remove(lease Lease) error {
	ctx, cancel := context.WithTimeout(context.Background(), CleanupTimeout)
	defer cancel()
	lease.Status = leaseRetiring
	m.unhealthy[lease.Generation] = true
	prepareErr := m.mps.PrepareStop(&lease)
	if err := m.persistLease(lease); err != nil {
		return errors.Join(prepareErr, err)
	}
	if prepareErr != nil {
		return fmt.Errorf("prepare MPS cleanup for lease %s: %w", lease.Generation, prepareErr)
	}
	if err := m.mps.Stop(ctx, lease); err != nil {
		return fmt.Errorf("stop MPS lease %s: %w", lease.Generation, err)
	}
	for _, path := range []string{lease.Pipe, lease.Directory, lease.Log} {
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	delete(m.leases, lease.Generation)
	if err := storeJSON(m.journal(), m.leases); err != nil {
		m.leases[lease.Generation] = lease
		return err
	}
	delete(m.unhealthy, lease.Generation)
	return nil
}

func (m *Manager) verifyLeaseReady(ctx context.Context, lease Lease) error {
	for _, path := range []string{lease.Config(), lease.Ledger(), m.options.HookLibrary} {
		if _, err := os.Stat(path); err != nil {
			return err
		}
	}
	if lease.ServerPID <= 0 || lease.ServerBirth == 0 {
		return errors.New("MPS lease has no recorded server identity")
	}
	return m.mps.Check(ctx, lease)
}

func (m *Manager) setLeaseHealth(generation string, healthy bool) {
	if healthy {
		delete(m.unhealthy, generation)
	} else {
		m.unhealthy[generation] = true
	}
}

func (m *Manager) checkReservedLease(outerCtx, leaseCtx context.Context, lease Lease) error {
	if lease.Status != leaseReserved {
		m.setLeaseHealth(lease.Generation, false)
		return errors.New("lease is not reserved")
	}
	if outerCtx.Err() != nil {
		return outerCtx.Err()
	}
	if err := m.verifyLeaseReady(leaseCtx, lease); err != nil {
		if outerCtx.Err() != nil {
			// Round budget expired while checking: preserve existing health state.
			return outerCtx.Err()
		}
		m.revokeConfirmations(lease)
		m.setLeaseHealth(lease.Generation, false)
		return err
	}
	m.setLeaseHealth(lease.Generation, true)
	return nil
}

func (m *Manager) checkReservedLeaseWithBudget(roundCtx context.Context, lease Lease) {
	if roundCtx.Err() != nil {
		return
	}
	healthCtx, cancel := context.WithTimeout(roundCtx, m.leaseTimeout())
	defer cancel()
	_ = m.checkReservedLease(roundCtx, healthCtx, lease)
}

func (m *Manager) reconcileTimeout() time.Duration {
	if m.reconcileBudget > 0 {
		return m.reconcileBudget
	}
	return CleanupTimeout
}

func (m *Manager) leaseTimeout() time.Duration {
	if m.leaseCheckTimeout > 0 {
		return m.leaseCheckTimeout
	}
	return reconcileLeaseTimeout
}

func (m *Manager) orderedGenerations() []string {
	keys := make([]string, 0, len(m.leases))
	for generation := range m.leases {
		keys = append(keys, generation)
	}
	slices.Sort(keys)
	if len(keys) <= 1 || m.reconcileCursor == "" {
		return keys
	}
	start := 0
	for i, key := range keys {
		if key > m.reconcileCursor {
			start = i
			break
		}
	}
	if start == 0 {
		return keys
	}
	return append(keys[start:], keys[:start]...)
}

func (m *Manager) markDraining(lease Lease) {
	m.setLeaseHealth(lease.Generation, false)
	if lease.Status == leaseDraining {
		return
	}
	lease.Status = leaseDraining
	if err := m.persistLease(lease); err != nil {
		log.Printf("persist draining lease %s: %v", lease.Generation, err)
	}
}

func (m *Manager) tryCleanupEndedLease(leaseCtx context.Context, evidence Evidence, lease Lease) {
	if lease.Status == leaseDraining {
		bound, ok := m.bind(leaseCtx, evidence, lease)
		if !ok {
			m.setLeaseHealth(lease.Generation, false)
			return
		}
		lease = bound
		ended, err := evidence.Ended(leaseCtx, lease)
		if err != nil || !ended {
			m.setLeaseHealth(lease.Generation, false)
			return
		}
	}
	clients, err := m.mps.Clients(leaseCtx, lease)
	canRemove := err == nil && len(clients) == 0
	if err != nil {
		m.revokeConfirmations(lease)
		if checker, ok := m.mps.(interface{ Stopped(Lease) (bool, error) }); ok {
			if stopped, stopErr := checker.Stopped(lease); stopErr == nil && stopped {
				canRemove = true
			}
		}
	}
	if !canRemove {
		m.markDraining(lease)
		return
	}
	if err := m.remove(lease); err != nil {
		log.Printf("clean up lease %s: %v", lease.Generation, err)
	}
}

func (m *Manager) UnhealthyIDs(resource string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for generation, lease := range m.leases {
		if resource != "" && lease.Resource != resource {
			continue
		}
		if lease.Status != leaseReserved || m.unhealthy[generation] {
			ids = append(ids, lease.IDs...)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (m *Manager) Check(ctx context.Context, resource string, ids []string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	for _, lease := range m.leases {
		if lease.Status == leaseReserved && lease.Resource == resource && slices.Equal(lease.IDs, sorted) {
			return m.checkReservedLease(ctx, ctx, lease)
		}
	}
	return errors.New("no ready lease for requested device IDs")
}

func (m *Manager) Signal() {
	select {
	case m.trigger <- struct{}{}:
	default:
	}
}

func (m *Manager) reconcile(ctx context.Context, evidence Evidence) {
	m.mu.Lock()
	defer m.mu.Unlock()
	roundCtx, cancel := context.WithTimeout(ctx, m.reconcileTimeout())
	defer cancel()
	var observed uint64
	var clientBirths map[int]uint64
	var tookSnapshot bool
	keys := m.orderedGenerations()
	skipped := false
	for _, generation := range keys {
		if roundCtx.Err() != nil {
			skipped = true
			break
		}
		lease, ok := m.leases[generation]
		if !ok {
			continue
		}
		leaseCtx, leaseCancel := context.WithTimeout(roundCtx, m.leaseTimeout())
		switch lease.Status {
		case leaseRetiring, leaseCreating:
			m.setLeaseHealth(generation, false)
			if err := m.remove(lease); err != nil {
				log.Printf("retry cleanup for %s: %v", generation, err)
			}
		case leaseDraining:
			m.setLeaseHealth(generation, false)
			m.tryCleanupEndedLease(leaseCtx, evidence, lease)
		case leaseReserved:
			bound, ok := m.bind(leaseCtx, evidence, lease)
			if !ok {
				m.checkReservedLeaseWithBudget(roundCtx, lease)
				break
			}
			lease = bound
			if !tookSnapshot {
				observed = confirmationTime()
				clientBirths = snapshotClientBirths("/proc")
				tookSnapshot = true
			}
			m.refreshLeaseClients(leaseCtx, evidence, lease, observed, clientBirths)
			ended, err := evidence.Ended(leaseCtx, lease)
			if err != nil || !ended {
				m.checkReservedLeaseWithBudget(roundCtx, lease)
				break
			}
			m.tryCleanupEndedLease(leaseCtx, evidence, lease)
		default:
			m.setLeaseHealth(generation, false)
		}
		leaseCancel()
		m.reconcileCursor = generation
	}
	if !skipped {
		m.reconcileCursor = ""
	}
}

func (m *Manager) bind(ctx context.Context, evidence Evidence, lease Lease) (Lease, bool) {
	if lease.Binding != nil {
		return lease, true
	}
	binding, err := evidence.Binding(ctx, lease)
	if err != nil || binding == nil {
		return lease, false
	}
	lease.Binding = binding
	m.leases[lease.Generation] = lease
	if err := storeJSON(m.journal(), m.leases); err != nil {
		log.Printf("persist lease binding %s: %v", lease.Generation, err)
		return lease, false
	}
	return lease, true
}

func (m *Manager) watchSlots(lease Lease) {
	if m.slotWatcher != nil {
		if err := m.slotWatcher.watch(lease); err != nil {
			log.Printf("watch process slot notifications for %s: %v", lease.Generation, err)
		}
	}
}

func (m *Manager) reconcileNotified(ctx context.Context, evidence Evidence, generations map[string]bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for generation := range generations {
		lease, ok := m.leases[generation]
		if !ok || lease.Status != leaseReserved {
			continue
		}
		ctx, cancel := context.WithTimeout(ctx, slotQueryTimeout)
		if lease, ok := m.bind(ctx, evidence, lease); ok {
			now := confirmationTime()
			m.refreshLeaseClients(ctx, evidence, lease, now, snapshotClientBirths(procRoot))
		}
		cancel()
	}
}
