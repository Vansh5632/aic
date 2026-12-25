package admission

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// SetPressure stores the PSI class the next scheduler pass reads.
func (s *Service) SetPressure(state string) {
	s.mu.Lock()
	s.pressure = state
	s.mu.Unlock()
}

func (s *Service) currentPressure() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pressure == "" {
		return PressureNormal
	}
	return s.pressure
}

// Schedule admits at most one fitting head per transaction, then repeats.
// A pass with nothing to admit returns nil.
func (s *Service) Schedule(ctx context.Context) error {
	for {
		admitted, err := s.admitNext(ctx)
		if err != nil || !admitted {
			return err
		}
	}
}

func (s *Service) admitNext(ctx context.Context) (bool, error) {
	admitted := false
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		admitted = false
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		policy, err := q.GetHostPolicy(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		heads, projects, caps, err := s.queueSnapshot(ctx, q, policy)
		if err != nil || len(heads) == 0 {
			return err
		}
		views := make([]RequestView, len(heads))
		for i, head := range heads {
			views[i] = head.RequestView
		}
		classes, admitID := ScheduleHeads(views, projects, caps, hostCharged(projects), s.currentPressure())
		changed := false
		for _, head := range heads {
			class := classes[head.ID]
			if head.ID == admitID && head.Queue == QueueRuntime {
				envID := ""
				if head.EnvironmentID != nil {
					envID = *head.EnvironmentID
				}
				reuse, err := reusableRuntimeCharge(ctx, q, envID, head.Demand)
				if err != nil {
					return err
				}
				if reuse {
					class = ClassAdmitted
				} else {
					allowSuccessor, err := recreateExecuting(ctx, q, envID)
					if err != nil {
						return err
					}
					gen, err := s.nextGeneration(ctx, q, envID)
					if err != nil {
						return err
					}
					if err := s.reserveRuntime(ctx, q, head.ProjectID, envID, gen, head.Demand.CPU, head.Demand.Memory, head.Demand.Pids, head.Demand.Swap, allowSuccessor); err != nil {
						if !errors.Is(err, ErrRejected) && !errors.Is(err, journal.ErrConflict) {
							return err
						}
						class = ClassWaitingCapacity
						admitID = ""
					}
				}
			}
			if head.ID == admitID && head.Queue == QueueStorage {
				if err := s.reserveStorage(ctx, q, head, policy.Generation); err != nil {
					if !errors.Is(err, ErrRejected) && !errors.Is(err, journal.ErrConflict) {
						return err
					}
					class = ClassWaitingCapacity
					admitID = ""
				}
			}
			if class == head.Class {
				continue
			}
			rows, err := q.UpdateAdmissionClass(ctx, sqlcgen.UpdateAdmissionClassParams{
				Class: class, ID: head.ID, Class_2: head.Class,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return journal.ErrStale
			}
			changed = true
		}
		admitted = admitID != "" || changed
		return nil
	})
	return admitted, err
}

// reserveStorage charges the chosen storage head in this admission transaction.
// The next pass sums non-released reservations, so the charge is visible before
// any filesystem quota change. A missing project id or an open reservation
// leaves the head unadmitted.
func (s *Service) reserveStorage(ctx context.Context, q *sqlcgen.Queries, head queueHead, policyGeneration int64) error {
	if head.ResourceID == nil || *head.ResourceID == "" {
		return fmt.Errorf("storage resource is required: %w", ErrRejected)
	}
	if head.OperationID == nil || *head.OperationID == "" {
		return fmt.Errorf("storage operation is required: %w", ErrRejected)
	}
	resourceID := *head.ResourceID
	row, err := q.GetStorageResource(ctx, resourceID)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("storage resource is missing: %w", ErrRejected)
	}
	if err != nil {
		return err
	}
	if row.XfsProjid == nil || *row.XfsProjid <= 0 {
		return fmt.Errorf("storage project id is missing: %w", ErrRejected)
	}
	_, err = q.GetOpenStorageReservation(ctx, resourceID)
	if err == nil {
		return fmt.Errorf("storage reservation is already open: %w", ErrRejected)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	return q.InsertStorageReservation(ctx, sqlcgen.InsertStorageReservationParams{
		ID: s.NewID(), ResourceID: resourceID, ProjectID: head.ProjectID, XfsProjid: *row.XfsProjid,
		ByteQuota: head.Demand.Bytes, InodeQuota: head.Demand.Inodes,
		State: string(lifecycle.AllocReserved), OperationID: *head.OperationID,
		PolicyGeneration: policyGeneration, CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
	})
}

// hostCharged is every project's charge. A fit check against one project
// would admit a request the host pool cannot hold.
func hostCharged(projects map[string]ProjectView) Demand {
	var host Demand
	for _, project := range projects {
		host.CPU += project.Charged.CPU
		host.Memory += project.Charged.Memory
		host.Swap += project.Charged.Swap
		host.Pids += project.Charged.Pids
		host.Bytes += project.Charged.Bytes
		host.Inodes += project.Charged.Inodes
	}
	return host
}

// queueHead is a waiting request that is the head of its project queue.
type queueHead struct {
	RequestView
	Class         string
	EnvironmentID *string
	ResourceID    *string
	OperationID   *string
}

func (s *Service) queueSnapshot(ctx context.Context, q *sqlcgen.Queries, policy sqlcgen.HostPolicy) ([]queueHead, map[string]ProjectView, Caps, error) {
	waiting, err := q.ListWaitingAdmissionRequests(ctx)
	if err != nil {
		return nil, nil, Caps{}, err
	}
	cpu, err := cpuAdmissionBudget(policy.WorkloadCpuMillis, policy.OvercommitNumerator, policy.OvercommitDenominator)
	if err != nil {
		return nil, nil, Caps{}, err
	}
	caps := Caps{
		CPU: cpu, Memory: policy.WorkloadMemoryBytes, Swap: policy.WorkloadSwapBytes, Pids: policy.WorkloadPids,
		Bytes: policy.StorageBytePool, Inodes: policy.StorageInodePool,
	}
	blocked, err := q.CountBlockedRuntimeAllocations(ctx)
	if err != nil {
		return nil, nil, Caps{}, err
	}
	budgets, err := q.ListProjectBudgets(ctx)
	if err != nil {
		return nil, nil, Caps{}, err
	}
	byProject := map[string]sqlcgen.ProjectBudget{}
	for _, row := range budgets {
		byProject[row.ProjectID] = row
	}
	chargedRuntime, err := q.ListChargedRuntimeAllocations(ctx)
	if err != nil {
		return nil, nil, Caps{}, err
	}
	chargedStorage, err := q.ListChargedStorageReservations(ctx)
	if err != nil {
		return nil, nil, Caps{}, err
	}
	projects := map[string]ProjectView{}
	ensure := func(projectID string) ProjectView {
		if view, ok := projects[projectID]; ok {
			return view
		}
		view := ProjectView{ID: projectID, Weight: 1}
		if row, ok := byProject[projectID]; ok {
			view.Weight = row.Weight
			view.CPU, view.Memory, view.Swap = row.CpuMillis, row.MemoryBytes, row.SwapBytes
			view.Pids, view.Bytes, view.Inodes = row.Pids, row.StorageBytes, row.StorageInodes
		}
		projects[projectID] = view
		return view
	}
	for _, row := range chargedRuntime {
		view := ensure(row.ProjectID)
		view.Charged.CPU += row.CpuMillis
		view.Charged.Memory += row.MemoryBytes
		view.Charged.Pids += row.Pids
		view.Charged.Swap += row.SwapBytes
		projects[row.ProjectID] = view
	}
	for _, row := range chargedStorage {
		view := ensure(row.ProjectID)
		view.Charged.Bytes += row.ByteQuota
		view.Charged.Inodes += row.InodeQuota
		projects[row.ProjectID] = view
	}
	seen := map[string]bool{}
	var heads []queueHead
	for _, row := range waiting {
		key := row.ProjectID + "/" + row.Queue
		if seen[key] {
			continue
		}
		seen[key] = true
		ensure(row.ProjectID)
		heads = append(heads, queueHead{
			RequestView: RequestView{
				ID: row.ID, ProjectID: row.ProjectID, Queue: row.Queue, Seq: row.EnqueueSeq,
				Demand: Demand{
					CPU: row.CpuMillis, Memory: row.MemoryBytes, Swap: row.SwapBytes, Pids: row.Pids,
					Bytes: row.StorageBytes, Inodes: row.StorageInodes,
				},
				Dependency: row.Queue == QueueRuntime && blocked > 0,
			},
			Class: row.Class, EnvironmentID: row.EnvironmentID,
			ResourceID: row.ResourceID, OperationID: row.OperationID,
		})
	}
	return heads, projects, caps, nil
}

func (s *Service) nextGeneration(ctx context.Context, q *sqlcgen.Queries, environmentID string) (int64, error) {
	raw, err := q.MaxRuntimeGeneration(ctx, environmentID)
	if err != nil {
		return 0, err
	}
	return asInt64(raw) + 1, nil
}

func asInt64(raw any) int64 {
	switch v := raw.(type) {
	case int64:
		return v
	case int:
		return int64(v)
	default:
		return 0
	}
}

func (s *Service) enqueue(ctx context.Context, q *sqlcgen.Queries, queue, projectID string, environmentID, resourceID *string, operationID, key string, demand Demand) error {
	if _, err := q.GetHostPolicy(ctx); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	fp := demandFingerprint(queue, demand)
	existing, err := q.GetAdmissionRequestByKey(ctx, sqlcgen.GetAdmissionRequestByKeyParams{
		ProjectID: projectID, Queue: queue, IdempotencyKey: key,
	})
	if err == nil {
		if !bytesEqual(existing.Fingerprint, fp) {
			return journal.ErrConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	seq, err := q.NextAdmissionSeq(ctx)
	if err != nil {
		return err
	}
	op := operationID
	err = q.InsertAdmissionRequest(ctx, sqlcgen.InsertAdmissionRequestParams{
		ID: s.NewID(), ProjectID: projectID, EnvironmentID: environmentID, ResourceID: resourceID,
		Queue: queue, Class: ClassQueued, EnqueueSeq: seq, IdempotencyKey: key, Fingerprint: fp,
		CpuMillis: demand.CPU, MemoryBytes: demand.Memory, Pids: demand.Pids, SwapBytes: demand.Swap,
		StorageBytes: demand.Bytes, StorageInodes: demand.Inodes, OperationID: &op, CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
	})
	if isUnique(err) {
		return fmt.Errorf("a request is already waiting: %w", ErrRejected)
	}
	return err
}

func demandFingerprint(queue string, demand Demand) []byte {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s %d %d %d %d %d %d", queue, demand.CPU, demand.Memory, demand.Pids, demand.Swap, demand.Bytes, demand.Inodes)))
	return sum[:]
}

func isUnique(err error) bool {
	var sqliteErr sqlite3.Error
	return errors.As(err, &sqliteErr) && sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique
}

// EnqueueStorage records a storage-quota request. The caller runs Schedule after it commits.
func (s *Service) EnqueueStorage(ctx context.Context, projectID, resourceID, operationID, key string, bytes, inodes int64) error {
	if bytes <= 0 || inodes <= 0 {
		return fmt.Errorf("storage quota is required: %w", ErrRejected)
	}
	resource := resourceID
	return s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		return s.enqueue(ctx, q, QueueStorage, projectID, nil, &resource, operationID, key, Demand{Bytes: bytes, Inodes: inodes})
	})
}

// CancelWaiting cancels one project's waiting runtime or storage request.
// A repeated cancel of a request that is already canceled writes nothing.
func (s *Service) CancelWaiting(ctx context.Context, projectID, environmentID, resourceID string) error {
	if projectID == "" {
		return fmt.Errorf("project is required: %w", ErrRejected)
	}
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		var rows []sqlcgen.AdmissionRequest
		var err error
		switch {
		case environmentID != "":
			rows, err = q.ListRuntimeAdmissionByEnvironment(ctx, &environmentID)
		case resourceID != "":
			rows, err = q.ListAdmissionByResource(ctx, &resourceID)
		default:
			return fmt.Errorf("environment or resource is required: %w", ErrRejected)
		}
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.ProjectID != projectID || !waitingClass(row.Class) {
				continue
			}
			n, err := q.UpdateAdmissionClass(ctx, sqlcgen.UpdateAdmissionClassParams{
				Class: ClassCanceled, ID: row.ID, Class_2: row.Class,
			})
			if err != nil {
				return err
			}
			if n != 1 {
				return journal.ErrStale
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.Schedule(ctx)
}

func waitingClass(class string) bool {
	switch class {
	case ClassQueued, ClassWaitingCapacity, ClassWaitingPressure, ClassWaitingDependency, ClassUnschedulable:
		return true
	default:
		return false
	}
}

// BudgetInput is a project weight and its optional hard caps.
// A nil cap leaves that resource uncapped by the project.
type BudgetInput struct {
	Weight              int64
	CPU, Memory, Pids   *int64
	Swap, Bytes, Inodes *int64
}

// SetProjectBudget stores the weight and the optional budget and bumps the generation.
func (s *Service) SetProjectBudget(ctx context.Context, projectID string, in BudgetInput) (sqlcgen.ProjectBudget, error) {
	if projectID == "" || in.Weight < 1 {
		return sqlcgen.ProjectBudget{}, fmt.Errorf("project weight must be positive: %w", ErrRejected)
	}
	for _, cap := range []*int64{in.CPU, in.Memory, in.Pids, in.Swap, in.Bytes, in.Inodes} {
		if cap != nil && *cap <= 0 {
			return sqlcgen.ProjectBudget{}, fmt.Errorf("a project budget must be positive: %w", ErrRejected)
		}
	}
	err := s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		if _, err := q.GetProject(ctx, projectID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		policy, err := q.GetHostPolicy(ctx)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("host policy is not recorded: %w", ErrRejected)
			}
			return err
		}
		if err := budgetWithinPool(policy, in); err != nil {
			return err
		}
		current, err := q.GetProjectBudget(ctx, projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return q.InsertProjectBudget(ctx, sqlcgen.InsertProjectBudgetParams{
				ProjectID: projectID, Weight: in.Weight, BudgetGeneration: 1,
				CpuMillis: in.CPU, MemoryBytes: in.Memory, Pids: in.Pids, SwapBytes: in.Swap,
				StorageBytes: in.Bytes, StorageInodes: in.Inodes,
			})
		}
		if err != nil {
			return err
		}
		if sameBudget(current, in) {
			return nil
		}
		rows, err := q.UpdateProjectBudget(ctx, sqlcgen.UpdateProjectBudgetParams{
			Weight: in.Weight, BudgetGeneration: current.BudgetGeneration + 1,
			CpuMillis: in.CPU, MemoryBytes: in.Memory, Pids: in.Pids, SwapBytes: in.Swap,
			StorageBytes: in.Bytes, StorageInodes: in.Inodes,
			ProjectID: projectID, BudgetGeneration_2: current.BudgetGeneration,
		})
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		return nil
	})
	if err != nil {
		return sqlcgen.ProjectBudget{}, err
	}
	if err := s.Schedule(ctx); err != nil {
		return sqlcgen.ProjectBudget{}, err
	}
	return s.DB.Queries().GetProjectBudget(ctx, projectID)
}

func budgetWithinPool(policy sqlcgen.HostPolicy, in BudgetInput) error {
	cpu, err := cpuAdmissionBudget(policy.WorkloadCpuMillis, policy.OvercommitNumerator, policy.OvercommitDenominator)
	if err != nil {
		return err
	}
	checks := []struct {
		name string
		cap  *int64
		pool int64
	}{
		{"cpu", in.CPU, cpu},
		{"memory", in.Memory, policy.WorkloadMemoryBytes},
		{"pids", in.Pids, policy.WorkloadPids},
		{"swap", in.Swap, policy.WorkloadSwapBytes},
		{"storage bytes", in.Bytes, policy.StorageBytePool},
		{"storage inodes", in.Inodes, policy.StorageInodePool},
	}
	for _, check := range checks {
		if check.cap != nil && *check.cap > check.pool {
			return fmt.Errorf("%s budget exceeds the host pool: %w", check.name, ErrRejected)
		}
	}
	return nil
}

func sameBudget(row sqlcgen.ProjectBudget, in BudgetInput) bool {
	return row.Weight == in.Weight && samePtr(row.CpuMillis, in.CPU) && samePtr(row.MemoryBytes, in.Memory) &&
		samePtr(row.Pids, in.Pids) && samePtr(row.SwapBytes, in.Swap) && samePtr(row.StorageBytes, in.Bytes) &&
		samePtr(row.StorageInodes, in.Inodes)
}

func samePtr(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// StorageAdmitted reports whether the newest storage request for this resource
// may be provisioned. No request means the caller is not using the queue.
func (s *Service) StorageAdmitted(ctx context.Context, resourceID string) (bool, error) {
	rows, err := s.DB.Queries().ListAdmissionByResource(ctx, &resourceID)
	if err != nil || len(rows) == 0 {
		return err == nil, err
	}
	return rows[len(rows)-1].Class == ClassAdmitted, nil
}

// StoppedReason explains an environment that should be running and is not:
// the host firewall is not ready, or its runtime ended without a stop request.
func (s *Service) StoppedReason(ctx context.Context, env sqlcgen.Environment) (string, error) {
	if env.DesiredState == lifecycle.DesiredRunning && env.ObservedState != string(lifecycle.EnvRunning) && !s.firewallReady() {
		if _, err := s.DB.Queries().GetWorkloadBinding(ctx, env.ID); err == nil {
			return "waiting for the host firewall to be rebuilt", nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
	}
	if env.DesiredState != lifecycle.DesiredRunning || env.ObservedState != string(lifecycle.EnvStopped) {
		return "", nil
	}
	row, err := s.DB.Queries().GetEnvironmentStart(ctx, env.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return row.EndedReason, err
}

// AdmissionClass is the newest runtime request class for an environment, or empty.
func (s *Service) AdmissionClass(ctx context.Context, environmentID string) (string, error) {
	rows, err := s.DB.Queries().ListRuntimeAdmissionByEnvironment(ctx, &environmentID)
	if err != nil || len(rows) == 0 {
		return "", err
	}
	return rows[len(rows)-1].Class, nil
}
