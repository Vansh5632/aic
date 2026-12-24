package admission

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"time"

	"github.com/vansh5632/aic/internal/journal"
	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

const opReserveRuntime = "RESERVE_RUNTIME"

// PolicyInput is the daemon configuration stored as one host policy generation.
// Every field is supplied by the operator. Nothing here is a compiled default.
type PolicyInput struct {
	WorkloadCPU      int64
	WorkloadMemory   int64
	WorkloadPids     int64
	WorkloadSwap     int64
	ControlCPU       int64
	ControlMemory    int64
	ControlPids      int64
	ControlSwap      int64
	HeadroomMemory   int64
	ControlMemoryLow int64
	CPUWeight        int64
	OvercommitNum    int64
	OvercommitDen    int64
	StorageBytes     int64
	StorageInodes    int64
	PSICpuHigh       int64
	PSICpuLow        int64
	PSIMemoryHigh    int64
	PSIMemoryLow     int64
	PSIIOHigh        int64
	PSIIOLow         int64
	PSISample        time.Duration
	PSISustain       time.Duration
	PSIRecovery      time.Duration
}

// ValidatePolicy rejects a policy that cannot be stored.
func ValidatePolicy(in PolicyInput) error {
	if in.WorkloadCPU <= 0 || in.WorkloadMemory <= 0 || in.WorkloadPids <= 0 || in.WorkloadSwap != 0 {
		return fmt.Errorf("workload cpu, memory, and pids are required and swap must be 0: %w", ErrRejected)
	}
	if in.ControlCPU <= 0 || in.ControlMemory <= 0 || in.ControlPids <= 0 || in.ControlSwap < 0 || in.ControlMemoryLow <= 0 {
		return fmt.Errorf("control pool and memory.low are required: %w", ErrRejected)
	}
	if in.ControlMemoryLow > in.ControlMemory {
		return fmt.Errorf("control memory.low exceeds the control memory pool: %w", ErrRejected)
	}
	if in.HeadroomMemory < 0 || in.CPUWeight < 1 || in.CPUWeight > 10000 {
		return fmt.Errorf("headroom and cpu.weight are invalid: %w", ErrRejected)
	}
	if in.OvercommitNum <= 0 || in.OvercommitDen <= 0 {
		return fmt.Errorf("cpu overcommit numerator and denominator are required: %w", ErrRejected)
	}
	if in.StorageBytes <= 0 || in.StorageInodes <= 0 {
		return fmt.Errorf("storage byte and inode pools are required: %w", ErrRejected)
	}
	if err := pressureThresholds(in); err != nil {
		return err
	}
	return nil
}

func pressureThresholds(in PolicyInput) error {
	pairs := []struct {
		name string
		high int64
		low  int64
	}{
		{"cpu", in.PSICpuHigh, in.PSICpuLow},
		{"memory", in.PSIMemoryHigh, in.PSIMemoryLow},
		{"io", in.PSIIOHigh, in.PSIIOLow},
	}
	for _, pair := range pairs {
		if pair.high <= 0 || pair.low < 0 || pair.low >= pair.high {
			return fmt.Errorf("psi %s thresholds are invalid: %w", pair.name, ErrRejected)
		}
	}
	if in.PSISample <= 0 || in.PSISustain <= 0 || in.PSIRecovery <= 0 {
		return fmt.Errorf("psi sample, sustain, and recovery durations are required: %w", ErrRejected)
	}
	return nil
}

// EnsurePolicy stores the operator policy. A smaller pool does not rewrite
// existing charges. It marks the policy overallocated instead.
func (s *Service) EnsurePolicy(ctx context.Context, in PolicyInput) error {
	if err := ValidatePolicy(in); err != nil {
		return err
	}
	return s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		sum, err := q.SumChargedRuntime(ctx)
		if err != nil {
			return err
		}
		budget, err := cpuAdmissionBudget(in.WorkloadCPU, in.OvercommitNum, in.OvercommitDen)
		if err != nil {
			return err
		}
		over := int64(0)
		if sum.CpuMillis > budget || sum.MemoryBytes > in.WorkloadMemory || sum.Pids > in.WorkloadPids || sum.SwapBytes > in.WorkloadSwap {
			over = 1
		}
		current, err := q.GetHostPolicy(ctx)
		if errors.Is(err, sql.ErrNoRows) {
			return q.InsertHostPolicy(ctx, policyParams(in, 1, over, s.Now()))
		}
		if err != nil {
			return err
		}
		if samePolicy(current, in) && current.Overallocated == over {
			return nil
		}
		rows, err := q.UpdateHostPolicy(ctx, updatePolicyParams(in, current.Generation+1, over, s.Now(), current.Generation))
		if err != nil {
			return err
		}
		if rows != 1 {
			return journal.ErrStale
		}
		return nil
	})
}

// ReserveRuntime charges one runtime generation. A repeated call for the same
// generation and the same quantities returns the original row. A different
// non-released generation is rejected unless this environment has an
// EXECUTING RECREATE operation, which may charge the successor while the
// older generation is still charged.
func (s *Service) ReserveRuntime(ctx context.Context, projectID, environmentID string, generation, cpu, memory, pids, swap int64) error {
	if projectID == "" || environmentID == "" || generation < 1 || cpu <= 0 || memory <= 0 || pids <= 0 || swap < 0 {
		return fmt.Errorf("runtime reservation is incomplete: %w", ErrRejected)
	}
	return s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		if err := store.RequireOpen(ctx, q); err != nil {
			return err
		}
		allowSuccessor, err := recreateExecuting(ctx, q, environmentID)
		if err != nil {
			return err
		}
		return s.reserveRuntime(ctx, q, projectID, environmentID, generation, cpu, memory, pids, swap, allowSuccessor)
	})
}

func (s *Service) reserveRuntime(ctx context.Context, q *sqlcgen.Queries, projectID, environmentID string, generation, cpu, memory, pids, swap int64, allowSuccessor bool) error {
	key := fmt.Sprintf("runtime/%s/%d", environmentID, generation)
	policy, err := q.GetHostPolicy(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("host policy is not recorded: %w", ErrRejected)
		}
		return err
	}
	budgetGen, budget, err := s.projectBudget(ctx, q, projectID)
	if err != nil {
		return err
	}
	fp := reservationFingerprint(cpu, memory, pids, swap, policy.Generation, budgetGen)
	if _, err := s.matchingOperation(ctx, q, projectID, key, fp); err == nil {
		// A matching reserve is idempotent only while this generation is still charged.
		// RELEASED is terminal. The same generation is not charged again.
		row, rowErr := q.GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
			EnvironmentID: environmentID, RuntimeGeneration: generation,
		})
		if rowErr != nil && !errors.Is(rowErr, sql.ErrNoRows) {
			return rowErr
		}
		if rowErr == nil && lifecycle.AllocState(row.State) == lifecycle.AllocReleased {
			return fmt.Errorf("runtime generation %d is released: %w", generation, ErrRejected)
		}
		return nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = q.GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
		EnvironmentID: environmentID, RuntimeGeneration: generation,
	})
	if err == nil {
		return fmt.Errorf("runtime generation %d is already charged: %w", generation, ErrRejected)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := rejectSecondRuntimeCharge(ctx, q, environmentID, generation, allowSuccessor); err != nil {
		return err
	}
	if policy.Overallocated != 0 {
		return fmt.Errorf("host policy is overallocated: %w", ErrRejected)
	}
	blocked, err := q.CountBlockedRuntimeAllocations(ctx)
	if err != nil {
		return err
	}
	if blocked > 0 {
		return fmt.Errorf("a charged allocation is still reconciling: %w", ErrRejected)
	}
	if err := fits(policy, budget, projectID, cpu, memory, pids, swap, q, ctx); err != nil {
		return err
	}
	op, err := s.insertReserveOperation(ctx, q, projectID, key, environmentID, fp)
	if err != nil {
		return err
	}
	return q.InsertRuntimeAllocation(ctx, sqlcgen.InsertRuntimeAllocationParams{
		ID: s.NewID(), EnvironmentID: environmentID, ProjectID: projectID, RuntimeGeneration: generation,
		OperationID: op, PolicyGeneration: policy.Generation, BudgetGeneration: budgetGen,
		CpuMillis: cpu, MemoryBytes: memory, Pids: pids, SwapBytes: swap,
		State: string(lifecycle.AllocReserved), CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
	})
}

// rejectSecondRuntimeCharge keeps one non-released row per environment.
// allowSuccessor is honored only while an EXECUTING RECREATE operation exists,
// and only for the one successor that overlaps the older generation.
func rejectSecondRuntimeCharge(ctx context.Context, q *sqlcgen.Queries, environmentID string, generation int64, allowSuccessor bool) error {
	rows, err := chargedRuntimeAllocations(ctx, q, environmentID)
	if err != nil {
		return err
	}
	others := 0
	for _, row := range rows {
		if row.RuntimeGeneration != generation {
			others++
		}
	}
	if others == 0 {
		return nil
	}
	if others == 1 && allowSuccessor {
		open, err := recreateExecuting(ctx, q, environmentID)
		if err != nil {
			return err
		}
		if open {
			return nil
		}
	}
	return fmt.Errorf("environment already has a charged runtime allocation: %w", ErrRejected)
}

func chargedRuntimeAllocations(ctx context.Context, q *sqlcgen.Queries, environmentID string) ([]sqlcgen.RuntimeAllocation, error) {
	rows, err := q.ListChargedRuntimeAllocations(ctx)
	if err != nil {
		return nil, err
	}
	matched := make([]sqlcgen.RuntimeAllocation, 0, 1)
	for _, row := range rows {
		if row.EnvironmentID == environmentID {
			matched = append(matched, row)
		}
	}
	return matched, nil
}

func recreateExecuting(ctx context.Context, q *sqlcgen.Queries, environmentID string) (bool, error) {
	ops, err := q.ListOperationsByState(ctx, string(lifecycle.OpExecuting))
	if err != nil {
		return false, err
	}
	for _, op := range ops {
		if op.OperationType == opRecreate && op.TargetID == environmentID {
			return true, nil
		}
	}
	return false, nil
}

// reusableRuntimeCharge is a start whose demand is already on a non-released
// row. Recreate is excluded: that head charges the next generation.
func reusableRuntimeCharge(ctx context.Context, q *sqlcgen.Queries, environmentID string, demand Demand) (bool, error) {
	if environmentID == "" {
		return false, nil
	}
	open, err := recreateExecuting(ctx, q, environmentID)
	if err != nil || open {
		return false, err
	}
	rows, err := chargedRuntimeAllocations(ctx, q, environmentID)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if row.CpuMillis == demand.CPU && row.MemoryBytes == demand.Memory && row.Pids == demand.Pids && row.SwapBytes == demand.Swap {
			return true, nil
		}
	}
	return false, nil
}

// Advance applies one allocation event. A stale generation does not change a newer row.
func (s *Service) Advance(ctx context.Context, environmentID string, generation int64, event lifecycle.AllocEvent) error {
	if environmentID == "" || generation < 1 {
		return fmt.Errorf("allocation identity is required: %w", ErrRejected)
	}
	return s.DB.WithImmediateTx(ctx, func(q *sqlcgen.Queries) error {
		row, err := q.GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
			EnvironmentID: environmentID, RuntimeGeneration: generation,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return s.staleOrMissing(ctx, q, environmentID, generation, event)
		}
		if err != nil {
			return err
		}
		if alreadyAdvanced(lifecycle.AllocState(row.State), event) {
			return nil
		}
		decision := lifecycle.ApplyAllocation(lifecycle.AllocState(row.State), event)
		switch decision.Class {
		case lifecycle.Valid:
			rows, err := q.UpdateRuntimeAllocationState(ctx, sqlcgen.UpdateRuntimeAllocationStateParams{
				State: decision.Next, ID: row.ID, State_2: row.State,
			})
			if err != nil {
				return err
			}
			if rows != 1 {
				return journal.ErrStale
			}
			return nil
		case lifecycle.Duplicate:
			return nil
		default:
			return fmt.Errorf("allocation %s %s: %w", row.State, event, ErrRejected)
		}
	})
}

func (s *Service) staleOrMissing(ctx context.Context, q *sqlcgen.Queries, environmentID string, generation int64, event lifecycle.AllocEvent) error {
	rows, err := q.ListChargedRuntimeAllocations(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.EnvironmentID == environmentID && row.RuntimeGeneration > generation {
			return fmt.Errorf("generation %d is older than %d: %w", generation, row.RuntimeGeneration, ErrRejected)
		}
	}
	if event == lifecycle.AllocReleasedEv {
		return nil
	}
	return ErrNotFound
}

func alreadyAdvanced(state lifecycle.AllocState, event lifecycle.AllocEvent) bool {
	if event == lifecycle.AllocExecute && state != lifecycle.AllocReserved && state != lifecycle.AllocReleased {
		return true
	}
	if event == lifecycle.AllocRetire && (state == lifecycle.AllocReleasing || state == lifecycle.AllocReleased) {
		return true
	}
	return false
}

func (s *Service) matchingOperation(ctx context.Context, q *sqlcgen.Queries, projectID, key string, fp []byte) (string, error) {
	existing, err := q.GetOperationByKey(ctx, sqlcgen.GetOperationByKeyParams{
		ScopeType: scopeProject, ScopeID: projectID, IdempotencyKey: key,
	})
	if err != nil {
		return "", err
	}
	if !bytesEqual(existing.Fingerprint, fp) {
		return "", journal.ErrConflict
	}
	return existing.ID, nil
}

func (s *Service) insertReserveOperation(ctx context.Context, q *sqlcgen.Queries, projectID, key, target string, fp []byte) (string, error) {
	id := s.NewID()
	err := q.InsertOperation(ctx, sqlcgen.InsertOperationParams{
		ID: id, ScopeType: scopeProject, ScopeID: projectID, IdempotencyKey: key,
		Fingerprint: fp, Payload: fp, State: string(lifecycle.OpSucceeded),
		OperationType: opReserveRuntime, TargetID: target, Revision: 1,
		CreatedAt: s.Now().UTC().Format(time.RFC3339Nano),
	})
	return id, err
}

func (s *Service) projectBudget(ctx context.Context, q *sqlcgen.Queries, projectID string) (int64, sqlcgen.ProjectBudget, error) {
	row, err := q.GetProjectBudget(ctx, projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return 1, sqlcgen.ProjectBudget{ProjectID: projectID, Weight: 1, BudgetGeneration: 1}, nil
	}
	if err != nil {
		return 0, sqlcgen.ProjectBudget{}, err
	}
	if row.Weight < 1 {
		return 0, sqlcgen.ProjectBudget{}, fmt.Errorf("project weight must be positive: %w", ErrRejected)
	}
	return row.BudgetGeneration, row, nil
}

func fits(policy sqlcgen.HostPolicy, budget sqlcgen.ProjectBudget, projectID string, cpu, memory, pids, swap int64, q *sqlcgen.Queries, ctx context.Context) error {
	host, err := q.SumChargedRuntime(ctx)
	if err != nil {
		return err
	}
	project, err := q.SumChargedRuntimeByProject(ctx, projectID)
	if err != nil {
		return err
	}
	cpuBudget, err := cpuAdmissionBudget(policy.WorkloadCpuMillis, policy.OvercommitNumerator, policy.OvercommitDenominator)
	if err != nil {
		return err
	}
	if err := room("host cpu", host.CpuMillis, cpu, cpuBudget); err != nil {
		return err
	}
	if err := room("host memory", host.MemoryBytes, memory, policy.WorkloadMemoryBytes); err != nil {
		return err
	}
	if err := room("host pids", host.Pids, pids, policy.WorkloadPids); err != nil {
		return err
	}
	if err := room("host swap", host.SwapBytes, swap, policy.WorkloadSwapBytes); err != nil {
		return err
	}
	if err := optionalRoom("project cpu", project.CpuMillis, cpu, budget.CpuMillis, cpuBudget); err != nil {
		return err
	}
	if err := optionalRoom("project memory", project.MemoryBytes, memory, budget.MemoryBytes, policy.WorkloadMemoryBytes); err != nil {
		return err
	}
	if err := optionalRoom("project pids", project.Pids, pids, budget.Pids, policy.WorkloadPids); err != nil {
		return err
	}
	if err := optionalRoom("project swap", project.SwapBytes, swap, budget.SwapBytes, policy.WorkloadSwapBytes); err != nil {
		return err
	}
	return nil
}

func room(name string, charged, demand, pool int64) error {
	if demand > pool || charged > pool-demand {
		return fmt.Errorf("%s reservation does not fit: %w", name, ErrRejected)
	}
	return nil
}

func optionalRoom(name string, charged, demand int64, budget *int64, hostPool int64) error {
	limit := hostPool
	if budget != nil {
		if *budget > hostPool {
			return fmt.Errorf("%s budget exceeds the host pool: %w", name, ErrRejected)
		}
		limit = *budget
	}
	return room(name, charged, demand, limit)
}

func cpuAdmissionBudget(pool, numerator, denominator int64) (int64, error) {
	if pool <= 0 || numerator <= 0 || denominator <= 0 {
		return 0, fmt.Errorf("cpu admission budget is invalid: %w", ErrRejected)
	}
	product := new(big.Int).Mul(big.NewInt(pool), big.NewInt(numerator))
	product.Div(product, big.NewInt(denominator))
	if !product.IsInt64() {
		return 0, fmt.Errorf("cpu admission budget overflows: %w", ErrRejected)
	}
	return product.Int64(), nil
}

func reservationFingerprint(cpu, memory, pids, swap, policyGen, budgetGen int64) []byte {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d %d %d %d %d %d", cpu, memory, pids, swap, policyGen, budgetGen)))
	return sum[:]
}

func samePolicy(row sqlcgen.HostPolicy, in PolicyInput) bool {
	return row.WorkloadCpuMillis == in.WorkloadCPU &&
		row.WorkloadMemoryBytes == in.WorkloadMemory &&
		row.WorkloadPids == in.WorkloadPids &&
		row.WorkloadSwapBytes == in.WorkloadSwap &&
		row.ControlCpuMillis == in.ControlCPU &&
		row.ControlMemoryBytes == in.ControlMemory &&
		row.ControlPids == in.ControlPids &&
		row.ControlSwapBytes == in.ControlSwap &&
		row.HeadroomMemoryBytes == in.HeadroomMemory &&
		row.ControlMemoryLowBytes == in.ControlMemoryLow &&
		row.CpuWeight == in.CPUWeight &&
		row.OvercommitNumerator == in.OvercommitNum &&
		row.OvercommitDenominator == in.OvercommitDen &&
		row.StorageBytePool == in.StorageBytes &&
		row.StorageInodePool == in.StorageInodes &&
		row.PsiCpuHigh == in.PSICpuHigh &&
		row.PsiCpuLow == in.PSICpuLow &&
		row.PsiMemoryHigh == in.PSIMemoryHigh &&
		row.PsiMemoryLow == in.PSIMemoryLow &&
		row.PsiIoHigh == in.PSIIOHigh &&
		row.PsiIoLow == in.PSIIOLow &&
		row.PsiSampleMs == in.PSISample.Milliseconds() &&
		row.PsiSustainMs == in.PSISustain.Milliseconds() &&
		row.PsiRecoveryMs == in.PSIRecovery.Milliseconds()
}

func policyParams(in PolicyInput, generation, over int64, now time.Time) sqlcgen.InsertHostPolicyParams {
	return sqlcgen.InsertHostPolicyParams{
		Generation: generation, WorkloadCpuMillis: in.WorkloadCPU, WorkloadMemoryBytes: in.WorkloadMemory,
		WorkloadPids: in.WorkloadPids, WorkloadSwapBytes: in.WorkloadSwap,
		ControlCpuMillis: in.ControlCPU, ControlMemoryBytes: in.ControlMemory, ControlPids: in.ControlPids,
		ControlSwapBytes: in.ControlSwap, HeadroomMemoryBytes: in.HeadroomMemory, ControlMemoryLowBytes: in.ControlMemoryLow,
		CpuWeight: in.CPUWeight, OvercommitNumerator: in.OvercommitNum, OvercommitDenominator: in.OvercommitDen,
		StorageBytePool: in.StorageBytes, StorageInodePool: in.StorageInodes,
		PsiCpuHigh: in.PSICpuHigh, PsiCpuLow: in.PSICpuLow, PsiMemoryHigh: in.PSIMemoryHigh, PsiMemoryLow: in.PSIMemoryLow,
		PsiIoHigh: in.PSIIOHigh, PsiIoLow: in.PSIIOLow,
		PsiSampleMs: in.PSISample.Milliseconds(), PsiSustainMs: in.PSISustain.Milliseconds(), PsiRecoveryMs: in.PSIRecovery.Milliseconds(),
		Overallocated: over, CreatedAt: now.UTC().Format(time.RFC3339Nano),
	}
}

// Admitted reports whether this generation may run a job. A missing policy
// is not admitted: the daemon always stores one before it serves.
func (s *Service) Admitted(ctx context.Context, environmentID string, generation int64) (bool, error) {
	err := runtimeAdmitted(ctx, s.DB.Queries(), environmentID, generation, true)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, ErrRejected) {
		return false, nil
	}
	return false, err
}

// runtimeAdmitted is the job gate. generation 0 uses the latest runtime.
// Without a host policy, submit still follows the pre-ledger rules.
func runtimeAdmitted(ctx context.Context, q *sqlcgen.Queries, environmentID string, generation int64, requirePolicy bool) error {
	policy, err := q.GetHostPolicy(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		if requirePolicy {
			return fmt.Errorf("host policy is missing: %w", ErrRejected)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if generation == 0 {
		rt, err := q.GetLatestRuntime(ctx, environmentID)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("runtime allocation is not active: %w", ErrRejected)
		}
		if err != nil {
			return err
		}
		generation = rt.Generation
	}
	alloc, err := q.GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
		EnvironmentID: environmentID, RuntimeGeneration: generation,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("runtime allocation is not active: %w", ErrRejected)
		}
		return err
	}
	if alloc.State != string(lifecycle.AllocActive) {
		return fmt.Errorf("runtime allocation is not active: %w", ErrRejected)
	}
	verdict, err := q.LatestEnforcementVerdict(ctx, alloc.ID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("enforcement verdict is missing: %w", ErrRejected)
		}
		return err
	}
	budgetGen := int64(1)
	budget, err := q.GetProjectBudget(ctx, alloc.ProjectID)
	if err == nil {
		budgetGen = budget.BudgetGeneration
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if verdict.Passed != 1 || verdict.RuntimeGeneration != generation || verdict.PolicyGeneration != policy.Generation || verdict.BudgetGeneration != budgetGen {
		return fmt.Errorf("enforcement verdict is not current: %w", ErrRejected)
	}
	return nil
}

func updatePolicyParams(in PolicyInput, generation, over int64, now time.Time, previous int64) sqlcgen.UpdateHostPolicyParams {
	inserted := policyParams(in, generation, over, now)
	return sqlcgen.UpdateHostPolicyParams{
		Generation: inserted.Generation, WorkloadCpuMillis: inserted.WorkloadCpuMillis, WorkloadMemoryBytes: inserted.WorkloadMemoryBytes,
		WorkloadPids: inserted.WorkloadPids, WorkloadSwapBytes: inserted.WorkloadSwapBytes,
		ControlCpuMillis: inserted.ControlCpuMillis, ControlMemoryBytes: inserted.ControlMemoryBytes,
		ControlPids: inserted.ControlPids, ControlSwapBytes: inserted.ControlSwapBytes,
		HeadroomMemoryBytes: inserted.HeadroomMemoryBytes, ControlMemoryLowBytes: inserted.ControlMemoryLowBytes,
		CpuWeight: inserted.CpuWeight, OvercommitNumerator: inserted.OvercommitNumerator, OvercommitDenominator: inserted.OvercommitDenominator,
		StorageBytePool: inserted.StorageBytePool, StorageInodePool: inserted.StorageInodePool,
		PsiCpuHigh: inserted.PsiCpuHigh, PsiCpuLow: inserted.PsiCpuLow, PsiMemoryHigh: inserted.PsiMemoryHigh, PsiMemoryLow: inserted.PsiMemoryLow,
		PsiIoHigh: inserted.PsiIoHigh, PsiIoLow: inserted.PsiIoLow,
		PsiSampleMs: inserted.PsiSampleMs, PsiSustainMs: inserted.PsiSustainMs, PsiRecoveryMs: inserted.PsiRecoveryMs,
		Overallocated: inserted.Overallocated, CreatedAt: inserted.CreatedAt, Generation_2: previous,
	}
}
