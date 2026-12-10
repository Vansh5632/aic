package admission

import "testing"

func TestVG13WeightOneAndWeightTwo(t *testing.T) {
	caps := Caps{CPU: 10000, Memory: 10000, Pids: 1000}
	projects := map[string]ProjectView{
		"light": {ID: "light", Weight: 1, Charged: Demand{CPU: 200, Memory: 200, Pids: 2}},
		"heavy": {ID: "heavy", Weight: 2, Charged: Demand{CPU: 200, Memory: 200, Pids: 2}},
	}
	heads := []RequestView{
		{ID: "late-heavy", ProjectID: "heavy", Queue: QueueRuntime, Seq: 2, Demand: Demand{CPU: 100, Memory: 100, Pids: 1}},
		{ID: "early-light", ProjectID: "light", Queue: QueueRuntime, Seq: 1, Demand: Demand{CPU: 100, Memory: 100, Pids: 1}},
	}
	classes, admit := ScheduleHeads(heads, projects, caps, Demand{CPU: 400, Memory: 400, Pids: 4}, PressureNormal)
	if admit != "late-heavy" || classes["late-heavy"] != ClassAdmitted || classes["early-light"] != ClassQueued {
		t.Fatalf("admit %s classes %v", admit, classes)
	}
	// Equal shares: weight 1 charged 2 and weight 2 charged 4. Enqueue order wins.
	projects["light"] = ProjectView{ID: "light", Weight: 1, Charged: Demand{Memory: 2}}
	projects["heavy"] = ProjectView{ID: "heavy", Weight: 2, Charged: Demand{Memory: 4}}
	_, admit = ScheduleHeads(heads, projects, caps, Demand{Memory: 6}, PressureNormal)
	if admit != "early-light" {
		t.Fatalf("tie admit %s", admit)
	}
}

func TestVG13ZeroChargeFollowsEnqueueOrder(t *testing.T) {
	caps := Caps{CPU: 1000, Memory: 1000, Pids: 100}
	projects := map[string]ProjectView{
		"a": {ID: "a", Weight: 2},
		"b": {ID: "b", Weight: 1},
	}
	heads := []RequestView{
		{ID: "second", ProjectID: "a", Queue: QueueRuntime, Seq: 2, Demand: Demand{CPU: 10, Memory: 10, Pids: 1}},
		{ID: "first", ProjectID: "b", Queue: QueueRuntime, Seq: 1, Demand: Demand{CPU: 10, Memory: 10, Pids: 1}},
	}
	_, admit := ScheduleHeads(heads, projects, caps, Demand{}, PressureNormal)
	if admit != "first" {
		t.Fatalf("admit %s", admit)
	}
}

func TestVG13HeadThatDoesNotFitStaysTheHead(t *testing.T) {
	caps := Caps{CPU: 1000, Memory: 1000, Pids: 100}
	projects := map[string]ProjectView{
		"a": {ID: "a", Weight: 1, Charged: Demand{Memory: 300}},
		"b": {ID: "b", Weight: 1},
	}
	heads := []RequestView{
		{ID: "too-big", ProjectID: "a", Queue: QueueRuntime, Seq: 1, Demand: Demand{CPU: 10, Memory: 800, Pids: 1}},
		{ID: "fits", ProjectID: "b", Queue: QueueRuntime, Seq: 2, Demand: Demand{CPU: 10, Memory: 100, Pids: 1}},
	}
	classes, admit := ScheduleHeads(heads, projects, caps, Demand{Memory: 300}, PressureNormal)
	if admit != "fits" || classes["too-big"] != ClassWaitingCapacity || classes["fits"] != ClassAdmitted {
		t.Fatalf("admit %s classes %v", admit, classes)
	}
}

func TestVG13ZeroPoolDropsOutAndPositiveDemandIsUnschedulable(t *testing.T) {
	caps := Caps{CPU: 1000, Memory: 1000, Pids: 100, Swap: 0}
	projects := map[string]ProjectView{"a": {ID: "a", Weight: 1}}
	heads := []RequestView{{
		ID: "swap", ProjectID: "a", Queue: QueueRuntime, Seq: 1,
		Demand: Demand{CPU: 10, Memory: 10, Pids: 1, Swap: 1},
	}}
	classes, admit := ScheduleHeads(heads, projects, caps, Demand{}, PressureNormal)
	if admit != "" || classes["swap"] != ClassUnschedulable {
		t.Fatalf("admit %s classes %v", admit, classes)
	}
	heads[0].Demand.Swap = 0
	_, admit = ScheduleHeads(heads, projects, caps, Demand{}, PressureNormal)
	if admit != "swap" {
		t.Fatalf("swap pool dropped, admit %s", admit)
	}
}

func TestVG13HostChargeBlocksARequestInsideItsOwnShare(t *testing.T) {
	caps := Caps{CPU: 10000, Memory: 4096, Pids: 1000}
	projects := map[string]ProjectView{
		"light":  {ID: "light", Weight: 1, Charged: Demand{Memory: 64}},
		"heavy":  {ID: "heavy", Weight: 2, Charged: Demand{Memory: 64}},
		"anchor": {ID: "anchor", Weight: 1, Charged: Demand{Memory: 2048}},
	}
	heads := []RequestView{
		{ID: "light-wait", ProjectID: "light", Queue: QueueRuntime, Seq: 1, Demand: Demand{CPU: 50, Memory: 3072, Pids: 1}},
		{ID: "heavy-next", ProjectID: "heavy", Queue: QueueRuntime, Seq: 2, Demand: Demand{CPU: 50, Memory: 3072, Pids: 1}},
	}
	classes, admit := ScheduleHeads(heads, projects, caps, Demand{Memory: 2176}, PressureNormal)
	if admit != "" || classes["light-wait"] != ClassWaitingCapacity || classes["heavy-next"] != ClassWaitingCapacity {
		t.Fatalf("held admit %s classes %v", admit, classes)
	}
	classes, admit = ScheduleHeads(heads, projects, caps, Demand{Memory: 128}, PressureNormal)
	if admit != "heavy-next" || classes["heavy-next"] != ClassAdmitted || classes["light-wait"] != ClassQueued {
		t.Fatalf("released admit %s classes %v", admit, classes)
	}
	projects["heavy"] = ProjectView{ID: "heavy", Weight: 2, Charged: Demand{Memory: 64 + 3072}}
	left := []RequestView{heads[0]}
	classes, admit = ScheduleHeads(left, projects, caps, Demand{Memory: 128 + 3072}, PressureNormal)
	if admit != "" || classes["light-wait"] != ClassWaitingCapacity {
		t.Fatalf("after the heavy charge admit %s classes %v", admit, classes)
	}
}
