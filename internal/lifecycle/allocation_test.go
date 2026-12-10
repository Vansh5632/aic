package lifecycle

import "testing"

func TestAllocationAllowListRejectsUnlistedPairs(t *testing.T) {
	events := []AllocEvent{
		AllocExecute, AllocVerified, AllocAmbiguous, AllocAbsent,
		AllocRetire, AllocReleasedEv, AllocMismatch, AllocMatched,
	}
	allowed := map[AllocState]map[AllocEvent]AllocState{
		AllocReserved:     {AllocExecute: AllocProvisioning},
		AllocProvisioning: {AllocVerified: AllocActive, AllocAmbiguous: AllocReconciling},
		AllocReconciling:  {AllocVerified: AllocActive, AllocAbsent: AllocReleasing, AllocMismatch: AllocBlocked},
		AllocActive:       {AllocRetire: AllocReleasing, AllocAmbiguous: AllocReconciling},
		AllocReleasing:    {AllocReleasedEv: AllocReleased, AllocAmbiguous: AllocBlocked},
		AllocBlocked:      {AllocAbsent: AllocReleasing, AllocMatched: AllocReconciling},
	}
	for _, state := range AllocStates() {
		for _, event := range events {
			got := ApplyAllocation(state, event)
			want, ok := allowed[state][event]
			if !ok {
				if state == AllocReleased && event == AllocReleasedEv {
					if got.Class != Duplicate || got.Next != string(AllocReleased) {
						t.Fatalf("second release %+v", got)
					}
					continue
				}
				if got.Class != Unlisted || got.Next != string(state) {
					t.Fatalf("%s + %s -> %+v", state, event, got)
				}
				continue
			}
			if got.Class != Valid || got.Next != string(want) {
				t.Fatalf("%s + %s -> %+v, want %s", state, event, got, want)
			}
		}
	}
}

func TestFR94DuplicateContainersClassifyAsMismatch(t *testing.T) {
	event, ok := ClassifyObservation(AllocReconciling, Observation{Matches: 2})
	if !ok || event != AllocMismatch {
		t.Fatalf("event %s ok %v", event, ok)
	}
	if got := ApplyAllocation(AllocReconciling, event); got.Next != string(AllocBlocked) {
		t.Fatalf("decision %+v", got)
	}
}

func TestClassifyObservationDoesNotReleaseAReservationWithNoContainer(t *testing.T) {
	if _, ok := ClassifyObservation(AllocReserved, Observation{}); ok {
		t.Fatal("reserved with no container was treated as absent")
	}
	event, ok := ClassifyObservation(AllocReleasing, Observation{})
	if !ok || event != AllocReleasedEv {
		t.Fatalf("releasing event %s ok %v", event, ok)
	}
}
