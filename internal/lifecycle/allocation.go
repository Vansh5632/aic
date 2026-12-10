package lifecycle

// AllocState is a capacity-ledger state. It is not an environment state.
type AllocState string

const (
	AllocReserved     AllocState = "RESERVED"
	AllocProvisioning AllocState = "PROVISIONING"
	AllocActive       AllocState = "ACTIVE"
	AllocReleasing    AllocState = "RELEASING"
	AllocReconciling  AllocState = "RECONCILING"
	AllocBlocked      AllocState = "BLOCKED"
	AllocReleased     AllocState = "RELEASED"
)

// AllocEvent is one allocation transition. An unlisted pair is rejected.
type AllocEvent string

const (
	AllocExecute    AllocEvent = "execute"
	AllocVerified   AllocEvent = "verified"
	AllocAmbiguous  AllocEvent = "ambiguous"
	AllocAbsent     AllocEvent = "absent"
	AllocRetire     AllocEvent = "retire"
	AllocReleasedEv AllocEvent = "released"
	AllocMismatch   AllocEvent = "mismatch"
	AllocMatched    AllocEvent = "matched"
)

// ApplyAllocation returns the next allocation state. RELEASED plus a second
// release is a duplicate and does not write. Any other unlisted pair keeps
// the current state.
func ApplyAllocation(state AllocState, event AllocEvent) Decision {
	if state == AllocReleased && event == AllocReleasedEv {
		return Decision{Class: Duplicate, Next: string(state)}
	}
	next, ok := allocationRule(state, event)
	if !ok {
		return Decision{Class: Unlisted, Next: string(state)}
	}
	if next == state {
		return Decision{Class: Duplicate, Next: string(state)}
	}
	return Decision{Class: Valid, Next: string(next)}
}

func allocationRule(state AllocState, event AllocEvent) (AllocState, bool) {
	switch state {
	case AllocReserved:
		if event == AllocExecute {
			return AllocProvisioning, true
		}
	case AllocProvisioning:
		switch event {
		case AllocVerified:
			return AllocActive, true
		case AllocAmbiguous:
			return AllocReconciling, true
		}
	case AllocReconciling:
		switch event {
		case AllocVerified:
			return AllocActive, true
		case AllocAbsent:
			return AllocReleasing, true
		case AllocMismatch:
			return AllocBlocked, true
		}
	case AllocActive:
		switch event {
		case AllocRetire:
			return AllocReleasing, true
		case AllocAmbiguous:
			return AllocReconciling, true
		}
	case AllocReleasing:
		switch event {
		case AllocReleasedEv:
			return AllocReleased, true
		case AllocAmbiguous:
			return AllocBlocked, true
		}
	case AllocBlocked:
		switch event {
		case AllocAbsent:
			return AllocReleasing, true
		case AllocMatched:
			return AllocReconciling, true
		}
	}
	return state, false
}

// AllocStates is every allocation state, in a stable order.
func AllocStates() []AllocState {
	return []AllocState{
		AllocReserved, AllocProvisioning, AllocActive, AllocReleasing,
		AllocReconciling, AllocBlocked, AllocReleased,
	}
}

// Observation is how many containers matched a generation, and whether the
// lookup itself failed.
type Observation struct {
	Matches int
	Failed  bool
}

// ClassifyObservation chooses the allocation event for one startup lookup.
// Zero matches of a generation that was not being created yet is not absence:
// the caller leaves RESERVED and PROVISIONING alone by getting ok=false.
func ClassifyObservation(state AllocState, seen Observation) (AllocEvent, bool) {
	if seen.Failed {
		if state == AllocActive || state == AllocReleasing {
			return AllocAmbiguous, true
		}
		return "", false
	}
	if seen.Matches > 1 {
		switch state {
		case AllocReconciling:
			return AllocMismatch, true
		case AllocProvisioning, AllocActive:
			return AllocAmbiguous, true
		default:
			return "", false
		}
	}
	if seen.Matches == 0 {
		switch state {
		case AllocReconciling, AllocBlocked:
			return AllocAbsent, true
		case AllocReleasing:
			return AllocReleasedEv, true
		case AllocActive:
			return AllocAmbiguous, true
		default:
			return "", false
		}
	}
	return "", false
}
