// Package network is the pure network model: state transitions, address
// selection, alias grammar, and the firewall text compiler. It does not
// open Docker, SQLite, or nftables.
package network

// State is the lifecycle of one logical network.
type State string

const (
	Allocating       State = "ALLOCATING"
	Provisioning     State = "PROVISIONING"
	Ready            State = "READY"
	RecoveryRequired State = "RECOVERY_REQUIRED"
	Degraded         State = "DEGRADED"
	DeleteRequested  State = "DELETE_REQUESTED"
	Deleting         State = "DELETING"
	Deleted          State = "DELETED"
)

// Event is one accepted network transition.
type Event string

const (
	EvProvision         Event = "provision"
	EvVerified          Event = "verified"
	EvDegraded          Event = "degraded"
	EvRecovered         Event = "recovered"
	EvDeleteRequested   Event = "delete_requested"
	EvDeleting          Event = "deleting"
	EvDeleted           Event = "deleted"
	EvAmbiguous         Event = "ambiguous"
	EvRecover           Event = "recover"
	EvRecoveredReady    Event = "recovered_ready"
	EvRecoveredDegraded Event = "recovered_degraded"
)

// ApplyNetwork returns the next network state. The bool is false when the
// transition is not in the ADR-0008 table.
func ApplyNetwork(state State, event Event) (State, bool) {
	switch state {
	case Allocating:
		switch event {
		case EvProvision:
			return Provisioning, true
		case EvAmbiguous:
			return RecoveryRequired, true
		}
	case Provisioning:
		switch event {
		case EvVerified:
			return Ready, true
		case EvDegraded:
			return Degraded, true
		case EvAmbiguous:
			return RecoveryRequired, true
		}
	case Ready:
		switch event {
		case EvDeleteRequested:
			return DeleteRequested, true
		case EvDegraded:
			return Degraded, true
		case EvAmbiguous, EvRecover:
			return RecoveryRequired, true
		}
	case Degraded:
		switch event {
		case EvRecovered:
			return Ready, true
		case EvDeleteRequested:
			return DeleteRequested, true
		case EvAmbiguous, EvRecover:
			return RecoveryRequired, true
		}
	case RecoveryRequired:
		switch event {
		case EvProvision:
			return Provisioning, true
		case EvRecoveredReady:
			return Ready, true
		case EvRecoveredDegraded:
			return Degraded, true
		case EvDeleteRequested:
			return DeleteRequested, true
		}
	case DeleteRequested:
		switch event {
		case EvDeleting:
			return Deleting, true
		case EvAmbiguous:
			return RecoveryRequired, true
		}
	case Deleting:
		switch event {
		case EvDeleted:
			return Deleted, true
		case EvAmbiguous:
			return RecoveryRequired, true
		}
	}
	return state, false
}

// AttachmentState is the lifecycle of one runtime attachment.
type AttachmentState string

const (
	Preparing        AttachmentState = "PREPARING"
	CreatingRuntime  AttachmentState = "CREATING_RUNTIME"
	Verifying        AttachmentState = "VERIFYING"
	Attached         AttachmentState = "ATTACHED"
	Detaching        AttachmentState = "DETACHING"
	DetachedVerified AttachmentState = "DETACHED_VERIFIED"
	AttachUnknown    AttachmentState = "UNKNOWN"
)

// AttachmentEvent is one accepted attachment transition.
type AttachmentEvent string

const (
	EvAttachCreated   AttachmentEvent = "created"
	EvAttachVerified  AttachmentEvent = "verified"
	EvAttachDetach    AttachmentEvent = "detach"
	EvAttachAmbiguous AttachmentEvent = "ambiguous"
	EvAttachRecover   AttachmentEvent = "recovered_preparing"
	EvAttachGone      AttachmentEvent = "recovered_detached"
)

// ApplyAttachment returns the next attachment state.
func ApplyAttachment(state AttachmentState, event AttachmentEvent) (AttachmentState, bool) {
	switch state {
	case Preparing:
		switch event {
		case EvAttachCreated:
			return CreatingRuntime, true
		case EvAttachAmbiguous:
			return AttachUnknown, true
		}
	case CreatingRuntime:
		switch event {
		case EvAttachCreated:
			return Verifying, true
		case EvAttachAmbiguous:
			return AttachUnknown, true
		}
	case Verifying:
		switch event {
		case EvAttachVerified:
			return Attached, true
		case EvAttachAmbiguous:
			return AttachUnknown, true
		}
	case Attached:
		switch event {
		case EvAttachDetach:
			return Detaching, true
		case EvAttachAmbiguous:
			return AttachUnknown, true
		}
	case Detaching:
		switch event {
		case EvAttachVerified:
			return DetachedVerified, true
		case EvAttachAmbiguous:
			return AttachUnknown, true
		}
	case AttachUnknown:
		switch event {
		case EvAttachRecover:
			return Preparing, true
		case EvAttachGone:
			return DetachedVerified, true
		}
	}
	return state, false
}

// SubnetState is the lifecycle of one reserved interval.
type SubnetState string

const (
	SubnetReserved  SubnetState = "RESERVED"
	SubnetAllocated SubnetState = "ALLOCATED"
	SubnetReleasing SubnetState = "RELEASING"
	SubnetReleased  SubnetState = "RELEASED"
	SubnetBlocked   SubnetState = "BLOCKED"
)

// SubnetEvent is one accepted subnet transition.
type SubnetEvent string

const (
	EvSubnetAllocated SubnetEvent = "allocated"
	EvSubnetRelease   SubnetEvent = "release"
	EvSubnetReleased  SubnetEvent = "released"
	EvSubnetBlocked   SubnetEvent = "blocked"
)

// ApplySubnet returns the next allocation state. RELEASED is reachable only
// from RELEASING, after verified cleanup.
func ApplySubnet(state SubnetState, event SubnetEvent) (SubnetState, bool) {
	switch state {
	case SubnetReserved:
		switch event {
		case EvSubnetAllocated:
			return SubnetAllocated, true
		case EvSubnetRelease:
			return SubnetReleasing, true
		case EvSubnetBlocked:
			return SubnetBlocked, true
		}
	case SubnetAllocated:
		switch event {
		case EvSubnetRelease:
			return SubnetReleasing, true
		case EvSubnetBlocked:
			return SubnetBlocked, true
		}
	case SubnetReleasing:
		switch event {
		case EvSubnetReleased:
			return SubnetReleased, true
		case EvSubnetBlocked:
			return SubnetBlocked, true
		}
	case SubnetBlocked:
		switch event {
		case EvSubnetRelease:
			return SubnetReleasing, true
		}
	}
	return state, false
}

// Authorization is the permission recorded for one attachment. It is not the
// physical attachment state. ATTACHED does not imply AUTHORIZED.
type Authorization string

const (
	AuthPending    Authorization = "PENDING"
	AuthAuthorized Authorization = "AUTHORIZED"
	AuthRevoking   Authorization = "REVOKING"
	AuthRevoked    Authorization = "REVOKED"
	AuthUnknown    Authorization = "UNKNOWN"
)

// AuthEvent is one accepted authorization transition from ADR-0008 section 18.
type AuthEvent string

const (
	EvAuthVerified  AuthEvent = "verified"
	EvAuthRevoke    AuthEvent = "revoke"
	EvAuthAbsent    AuthEvent = "absent"
	EvAuthUncertain AuthEvent = "uncertain"
)

// ApplyAuthorization returns the next authorization. REVOKED is terminal.
func ApplyAuthorization(state Authorization, event AuthEvent) (Authorization, bool) {
	switch state {
	case AuthPending:
		switch event {
		case EvAuthVerified:
			return AuthAuthorized, true
		case EvAuthUncertain:
			return AuthUnknown, true
		}
	case AuthAuthorized:
		switch event {
		case EvAuthRevoke:
			return AuthRevoking, true
		case EvAuthUncertain:
			return AuthUnknown, true
		}
	case AuthRevoking:
		switch event {
		case EvAuthAbsent:
			return AuthRevoked, true
		case EvAuthUncertain:
			return AuthUnknown, true
		}
	case AuthUnknown:
		switch event {
		case EvAuthVerified:
			return AuthAuthorized, true
		case EvAuthRevoke:
			return AuthRevoking, true
		case EvAuthAbsent:
			return AuthRevoked, true
		}
	}
	return state, false
}

// QuarantineState is one persistent quarantine reason. ENFORCED is only a
// verified kernel drop. RELEASED is only a verified release.
type QuarantineState string

const (
	QRequested  QuarantineState = "REQUESTED"
	QEnforcing  QuarantineState = "ENFORCING"
	QEnforced   QuarantineState = "ENFORCED"
	QRecovering QuarantineState = "RECOVERING"
	QFailed     QuarantineState = "ENFORCEMENT_FAILED"
	QReleased   QuarantineState = "RELEASED"
)

// QuarantineEvent is one accepted quarantine transition.
type QuarantineEvent string

const (
	EvQApply           QuarantineEvent = "apply"
	EvQVerified        QuarantineEvent = "verified"
	EvQFailed          QuarantineEvent = "failed"
	EvQRelease         QuarantineEvent = "release"
	EvQReleaseVerified QuarantineEvent = "release_verified"
)

// ApplyQuarantine returns the next quarantine state.
func ApplyQuarantine(state QuarantineState, event QuarantineEvent) (QuarantineState, bool) {
	switch state {
	case QRequested:
		switch event {
		case EvQApply:
			return QEnforcing, true
		case EvQFailed:
			return QFailed, true
		case EvQRelease:
			return QRecovering, true
		}
	case QEnforcing:
		switch event {
		case EvQVerified:
			return QEnforced, true
		case EvQFailed:
			return QFailed, true
		}
	case QEnforced:
		switch event {
		case EvQApply:
			return QEnforcing, true
		case EvQFailed:
			return QFailed, true
		case EvQRelease:
			return QRecovering, true
		}
	case QFailed:
		switch event {
		case EvQApply:
			return QEnforcing, true
		case EvQRelease:
			return QRecovering, true
		}
	case QRecovering:
		switch event {
		case EvQVerified:
			return QEnforced, true
		case EvQFailed:
			return QFailed, true
		case EvQReleaseVerified:
			return QReleased, true
		}
	}
	return state, false
}
