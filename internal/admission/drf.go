package admission

import "math/big"

// Queue names match the admission_requests.queue check.
const (
	QueueRuntime = "runtime"
	QueueStorage = "storage"
)

// Admission classes match the admission_requests.class check.
const (
	ClassQueued            = "QUEUED"
	ClassWaitingCapacity   = "WAITING_CAPACITY"
	ClassWaitingPressure   = "WAITING_PRESSURE"
	ClassWaitingDependency = "WAITING_DEPENDENCY"
	ClassUnschedulable     = "UNSCHEDULABLE"
	ClassAdmitted          = "ADMITTED"
	ClassCanceled          = "CANCELED"
	ClassFailed            = "FAILED"
)

// Pressure is the host PSI class. NORMAL admits. The other three hold starts.
const (
	PressureNormal    = "NORMAL"
	PressurePressured = "PRESSURED"
	PressureCritical  = "CRITICAL"
	PressureUnknown   = "UNKNOWN"
)

// Demand is one request or one project's charged sum.
type Demand struct {
	CPU, Memory, Swap, Pids, Bytes, Inodes int64
}

// Caps is the host admission pool. A zero pool drops that resource out of the share.
type Caps struct {
	CPU, Memory, Swap, Pids, Bytes, Inodes int64
}

// ProjectView is the weight, the charge, and the optional hard budget.
// A nil budget pointer means that resource has no project cap.
type ProjectView struct {
	ID      string
	Weight  int64
	Charged Demand
	CPU     *int64
	Memory  *int64
	Swap    *int64
	Pids    *int64
	Bytes   *int64
	Inodes  *int64
}

// RequestView is one queue head. The scheduler does not pass a non-head.
type RequestView struct {
	ID         string
	ProjectID  string
	Queue      string
	Seq        int64
	Demand     Demand
	Dependency bool
}

type resource struct {
	demand  func(Demand) int64
	cap     func(Caps) int64
	charged func(Demand) int64
	budget  func(ProjectView) *int64
}

func runtimeResources() []resource {
	return []resource{
		{func(d Demand) int64 { return d.CPU }, func(c Caps) int64 { return c.CPU }, func(d Demand) int64 { return d.CPU }, func(p ProjectView) *int64 { return p.CPU }},
		{func(d Demand) int64 { return d.Memory }, func(c Caps) int64 { return c.Memory }, func(d Demand) int64 { return d.Memory }, func(p ProjectView) *int64 { return p.Memory }},
		{func(d Demand) int64 { return d.Swap }, func(c Caps) int64 { return c.Swap }, func(d Demand) int64 { return d.Swap }, func(p ProjectView) *int64 { return p.Swap }},
		{func(d Demand) int64 { return d.Pids }, func(c Caps) int64 { return c.Pids }, func(d Demand) int64 { return d.Pids }, func(p ProjectView) *int64 { return p.Pids }},
	}
}

func storageResources() []resource {
	return []resource{
		{func(d Demand) int64 { return d.Bytes }, func(c Caps) int64 { return c.Bytes }, func(d Demand) int64 { return d.Bytes }, func(p ProjectView) *int64 { return p.Bytes }},
		{func(d Demand) int64 { return d.Inodes }, func(c Caps) int64 { return c.Inodes }, func(d Demand) int64 { return d.Inodes }, func(p ProjectView) *int64 { return p.Inodes }},
	}
}

func resourcesFor(queue string) []resource {
	if queue == QueueStorage {
		return storageResources()
	}
	return runtimeResources()
}

// ScheduleHeads classifies every head and chooses at most one to admit.
// charged is the host sum, not one project's sum. Comparison uses math/big,
// so the cross-products do not wrap.
func ScheduleHeads(heads []RequestView, projects map[string]ProjectView, caps Caps, charged Demand, pressure string) (map[string]string, string) {
	classes := make(map[string]string, len(heads))
	var eligible []RequestView
	for _, head := range heads {
		class := classifyHead(head, projects[head.ProjectID], caps, charged, pressure)
		classes[head.ID] = class
		if class == ClassQueued {
			eligible = append(eligible, head)
		}
	}
	admit := ""
	for _, head := range eligible {
		if admit == "" || betterHead(head, findHead(eligible, admit), projects, caps) {
			admit = head.ID
		}
	}
	if admit != "" {
		classes[admit] = ClassAdmitted
	}
	return classes, admit
}

func findHead(heads []RequestView, id string) RequestView {
	for _, head := range heads {
		if head.ID == id {
			return head
		}
	}
	return RequestView{}
}

func classifyHead(head RequestView, project ProjectView, caps Caps, charged Demand, pressure string) string {
	short := false
	for _, r := range resourcesFor(head.Queue) {
		pool := r.cap(caps)
		demand := r.demand(head.Demand)
		if pool == 0 {
			if demand > 0 {
				return ClassUnschedulable
			}
			continue
		}
		if demand > pool {
			return ClassUnschedulable
		}
		if budget := r.budget(project); budget != nil && demand > *budget {
			return ClassUnschedulable
		}
		if r.charged(charged)+demand > pool {
			short = true
		}
		if budget := r.budget(project); budget != nil && r.charged(project.Charged)+demand > *budget {
			short = true
		}
	}
	if short {
		return ClassWaitingCapacity
	}
	if head.Queue == QueueRuntime && pressureBlocksStart(pressure) {
		return ClassWaitingPressure
	}
	if head.Dependency {
		return ClassWaitingDependency
	}
	return ClassQueued
}

func pressureBlocksStart(pressure string) bool {
	switch pressure {
	case "", PressureNormal:
		return false
	default:
		return true
	}
}

// betterHead reports whether a should be admitted before b.
// The order is dominant share, then enqueue sequence, then project id.
func betterHead(a, b RequestView, projects map[string]ProjectView, caps Caps) bool {
	cmp := compareDominant(projects[a.ProjectID], a.Queue, projects[b.ProjectID], b.Queue, caps)
	if cmp < 0 {
		return true
	}
	if cmp > 0 {
		return false
	}
	if a.Seq != b.Seq {
		return a.Seq < b.Seq
	}
	return a.ProjectID < b.ProjectID
}

func compareDominant(a ProjectView, aQueue string, b ProjectView, bQueue string, caps Caps) int {
	aCharged, aWeight, aCap, aOK := argmaxShare(a, aQueue, caps)
	bCharged, bWeight, bCap, bOK := argmaxShare(b, bQueue, caps)
	if !aOK && !bOK {
		return 0
	}
	if !aOK {
		return -1
	}
	if !bOK {
		return 1
	}
	if shareLess(aCharged, aWeight, aCap, bCharged, bWeight, bCap) {
		return -1
	}
	if shareLess(bCharged, bWeight, bCap, aCharged, aWeight, aCap) {
		return 1
	}
	return 0
}

func argmaxShare(project ProjectView, queue string, caps Caps) (int64, int64, int64, bool) {
	weight := project.Weight
	if weight < 1 {
		weight = 1
	}
	var charged, capacity int64
	ok := false
	for _, r := range resourcesFor(queue) {
		pool := r.cap(caps)
		if pool <= 0 {
			continue
		}
		next := r.charged(project.Charged)
		if !ok || shareLess(charged, weight, capacity, next, weight, pool) {
			charged, capacity, ok = next, pool, true
		}
	}
	return charged, weight, capacity, ok
}

// shareLess reports charged1/(weight1*cap1) < charged2/(weight2*cap2).
func shareLess(charged1, weight1, cap1, charged2, weight2, cap2 int64) bool {
	left := mul3(charged1, weight2, cap2)
	right := mul3(charged2, weight1, cap1)
	return left.Cmp(right) < 0
}

func mul3(a, b, c int64) *big.Int {
	out := new(big.Int).Mul(big.NewInt(a), big.NewInt(b))
	return out.Mul(out, big.NewInt(c))
}
