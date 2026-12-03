package storage

// ResourceState is the lifecycle of one project-owned resource.
type ResourceState string

const (
	ResProvisioning    ResourceState = "PROVISIONING"
	ResReady           ResourceState = "READY"
	ResProvisionFailed ResourceState = "PROVISION_FAILED"
	ResDeleteRequested ResourceState = "DELETE_REQUESTED"
	ResQuarantined     ResourceState = "QUARANTINED"
	ResPurged          ResourceState = "PURGED"
	ResRecovery        ResourceState = "RECOVERY_REQUIRED"
)

// ResourceEvent is one accepted resource transition.
type ResourceEvent string

const (
	EvPublished            ResourceEvent = "published"
	EvPublishFailed        ResourceEvent = "publish_failed"
	EvDeleteRequested      ResourceEvent = "delete_requested"
	EvQuarantined          ResourceEvent = "quarantined"
	EvPurged               ResourceEvent = "purged"
	EvRecovery             ResourceEvent = "recovery_required"
	EvRecoveredReady       ResourceEvent = "recovered_ready"
	EvRecoveredQuarantined ResourceEvent = "recovered_quarantined"
	EvRecoveredPurged      ResourceEvent = "recovered_purged"
)

// ApplyResource returns the next resource state. The bool is false when the
// transition is not in the ADR-0013 table.
func ApplyResource(state ResourceState, event ResourceEvent) (ResourceState, bool) {
	switch state {
	case ResProvisioning:
		switch event {
		case EvPublished:
			return ResReady, true
		case EvPublishFailed:
			return ResProvisionFailed, true
		case EvRecovery:
			return ResRecovery, true
		}
	case ResReady:
		switch event {
		case EvDeleteRequested:
			return ResDeleteRequested, true
		case EvRecovery:
			return ResRecovery, true
		}
	case ResDeleteRequested:
		switch event {
		case EvQuarantined:
			return ResQuarantined, true
		case EvRecovery:
			return ResRecovery, true
		}
	case ResQuarantined:
		switch event {
		case EvPurged:
			return ResPurged, true
		case EvRecovery:
			return ResRecovery, true
		}
	case ResRecovery:
		switch event {
		case EvRecoveredReady:
			return ResReady, true
		case EvRecoveredQuarantined:
			return ResQuarantined, true
		case EvRecoveredPurged:
			return ResPurged, true
		}
	}
	return state, false
}

// BindingState is the reservation lifecycle.
type BindingState string

const (
	BindActive   BindingState = "ACTIVE"
	BindRevoking BindingState = "REVOKING"
	BindRemoved  BindingState = "REMOVED"
)

// BindingEvent is one accepted binding transition.
type BindingEvent string

const (
	BindRevoke   BindingEvent = "revoke"
	BindDetached BindingEvent = "detached"
)

// ApplyBinding returns the next binding state.
func ApplyBinding(state BindingState, event BindingEvent) (BindingState, bool) {
	switch state {
	case BindActive:
		if event == BindRevoke {
			return BindRevoking, true
		}
	case BindRevoking:
		if event == BindDetached {
			return BindRemoved, true
		}
	}
	return state, false
}

const (
	AccessVerifiedRO = "VERIFIED_RO"
	AccessVerifiedRW = "VERIFIED_RW"
	AccessUnknown    = "UNKNOWN"
	AccessDetached   = "DETACHED_VERIFIED"
	ModeReadOnly     = "READ_ONLY"
	ModeExclusive    = "EXCLUSIVE_RW"
	KindSource       = "SOURCE_TREE"
	KindData         = "DATA"
)

// ApplyAccess returns the next observed mount access.
func ApplyAccess(access, next string) bool {
	switch access {
	case "":
		return next == AccessVerifiedRO || next == AccessVerifiedRW || next == AccessUnknown
	case AccessUnknown:
		return next == AccessVerifiedRO || next == AccessVerifiedRW || next == AccessDetached
	case AccessVerifiedRO, AccessVerifiedRW:
		return next == AccessDetached
	default:
		return false
	}
}
