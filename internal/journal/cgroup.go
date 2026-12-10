package journal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/vansh5632/aic/internal/lifecycle"
	"github.com/vansh5632/aic/internal/store/sqlcgen"
)

// ErrCgroupAbsent means the container has no cgroup to read yet.
// A later pass reads it again. It is not a failed verdict.
var ErrCgroupAbsent = errors.New("cgroup is not present yet")

// CgroupView is the kernel view the journal compares with a reservation.
type CgroupView struct {
	MemoryMax   int64
	CPUMillis   int64
	PidsMax     int64
	SwapMax     int64
	Unlimited   bool
	Controllers map[string]bool
	SubtreeOK   bool
	Ancestors   []string
}

// Cgroups reads the cgroup of one container. The journal does not open cgroupfs.
type Cgroups interface {
	Read(ctx context.Context, containerID string) (CgroupView, error)
}

// MatchCgroup returns an empty string when the view is the reservation.
// Any other string is the reason a verdict fails.
func MatchCgroup(view CgroupView, parent string, cpu, memory, pids, swap int64) string {
	if parent == "" {
		return "missing parent"
	}
	if !containsAncestor(view.Ancestors, parent) {
		return "wrong parent"
	}
	if !view.SubtreeOK || !view.Controllers["cpu"] || !view.Controllers["memory"] || !view.Controllers["pids"] {
		return "missing controller"
	}
	if view.Unlimited || view.CPUMillis != cpu || view.MemoryMax != memory || view.PidsMax != pids || view.SwapMax != swap {
		return "mismatched limit"
	}
	return ""
}

func (l *Loop) runtimeQueued(ctx context.Context, environmentID string) (bool, error) {
	if l.Capacity == nil {
		return false, nil
	}
	rows, err := l.DB.Queries().ListRuntimeAdmissionByEnvironment(ctx, &environmentID)
	if err != nil || len(rows) == 0 {
		return false, err
	}
	switch rows[len(rows)-1].Class {
	case "ADMITTED", "CANCELED", "FAILED":
		return false, nil
	default:
		return true, nil
	}
}

func containsAncestor(names []string, parent string) bool {
	for _, name := range names {
		if name == parent {
			return true
		}
	}
	return false
}

// verifyCgroup writes a verdict for this generation. A passing verdict is what
// moves PROVISIONING to ACTIVE. The caller ignores ErrCgroupAbsent until the
// container is running.
func (l *Loop) verifyCgroup(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error {
	if l.Cgroups == nil || l.Capacity == nil {
		return nil
	}
	if runtime.ContainerID == nil || *runtime.ContainerID == "" {
		return ErrCgroupAbsent
	}
	alloc, err := l.DB.Queries().GetRuntimeAllocation(ctx, sqlcgen.GetRuntimeAllocationParams{
		EnvironmentID: env.ID, RuntimeGeneration: runtime.Generation,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("runtime allocation is missing: %w", ErrNotFound)
		}
		return err
	}
	parent := ""
	if l.Slices != nil {
		parent, err = l.workloadParent(ctx, env.ProjectID)
		if err != nil {
			return err
		}
	}
	view, err := l.Cgroups.Read(ctx, *runtime.ContainerID)
	if err != nil {
		if errors.Is(err, ErrCgroupAbsent) {
			return ErrCgroupAbsent
		}
		return err
	}
	detail := MatchCgroup(view, parent, alloc.CpuMillis, alloc.MemoryBytes, alloc.Pids, alloc.SwapBytes)
	policyGen, budgetGen, err := l.verdictGenerations(ctx, env.ProjectID, alloc)
	if err != nil {
		return err
	}
	passed := int64(0)
	if detail == "" {
		passed = 1
	}
	if l.NewID == nil {
		l.NewID = newID
	}
	if l.Now == nil {
		l.Now = time.Now
	}
	if err := l.DB.Queries().InsertEnforcementVerdict(ctx, sqlcgen.InsertEnforcementVerdictParams{
		ID: l.NewID(), AllocationID: alloc.ID, RuntimeGeneration: runtime.Generation,
		PolicyGeneration: policyGen, BudgetGeneration: budgetGen, Passed: passed, Detail: detail,
		CreatedAt: l.Now().UTC().Format(time.RFC3339Nano),
	}); err != nil {
		return err
	}
	if detail != "" {
		if err := l.advanceAlloc(ctx, env.ID, runtime.Generation, alloc.State, lifecycle.AllocAmbiguous); err != nil {
			return err
		}
		if err := l.stopWorkload(ctx, *runtime.ContainerID); err != nil {
			return err
		}
		return fmt.Errorf("cgroup verdict failed: %s cpu=%d memory=%d pids=%d swap=%d unlimited=%t", detail, view.CPUMillis, view.MemoryMax, view.PidsMax, view.SwapMax, view.Unlimited)
	}
	if alloc.State == string(lifecycle.AllocProvisioning) {
		if err := hit("after_cgroup_verify_before_active"); err != nil {
			return err
		}
	}
	return l.advanceAlloc(ctx, env.ID, runtime.Generation, alloc.State, lifecycle.AllocVerified)
}

func (l *Loop) advanceAlloc(ctx context.Context, environmentID string, generation int64, state string, event lifecycle.AllocEvent) error {
	decision := lifecycle.ApplyAllocation(lifecycle.AllocState(state), event)
	if decision.Class != lifecycle.Valid {
		return nil
	}
	return l.Capacity.Advance(ctx, environmentID, generation, event)
}

func (l *Loop) stopWorkload(ctx context.Context, containerID string) error {
	seen, err := l.Runtime.Inspect(ctx, containerID)
	if err != nil || !seen.Running {
		return nil
	}
	seconds := int(l.Policy.RuntimeStop / time.Second)
	return l.Runtime.Stop(ctx, containerID, seconds)
}

func (l *Loop) verdictGenerations(ctx context.Context, projectID string, alloc sqlcgen.RuntimeAllocation) (int64, int64, error) {
	policyGen := alloc.PolicyGeneration
	policy, err := l.DB.Queries().GetHostPolicy(ctx)
	if err == nil {
		policyGen = policy.Generation
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	budgetGen := int64(1)
	budget, err := l.DB.Queries().GetProjectBudget(ctx, projectID)
	if err == nil {
		budgetGen = budget.BudgetGeneration
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, 0, err
	}
	return policyGen, budgetGen, nil
}
