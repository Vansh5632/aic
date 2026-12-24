package gateway

// ExposureDesired is the authorized exposure intent.
type ExposureDesired string

const (
	DesiredEnabled         ExposureDesired = "ENABLED"
	DesiredDisabled        ExposureDesired = "DISABLED"
	DesiredDeleteRequested ExposureDesired = "DELETE_REQUESTED"
)

// ExposureObserved is the recorded exposure outcome.
type ExposureObserved string

const (
	ObservedProvisioning     ExposureObserved = "PROVISIONING"
	ObservedListening        ExposureObserved = "LISTENING"
	ObservedActive           ExposureObserved = "ACTIVE"
	ObservedUnavailable      ExposureObserved = "UNAVAILABLE"
	ObservedDraining         ExposureObserved = "DRAINING"
	ObservedClosing          ExposureObserved = "CLOSING"
	ObservedClosed           ExposureObserved = "CLOSED"
	ObservedRecoveryRequired ExposureObserved = "RECOVERY_REQUIRED"
	ObservedPortConflict     ExposureObserved = "PORT_CONFLICT"
)

// ListenerState is one host-port reservation.
type ListenerState string

const (
	ListenerReserved     ListenerState = "RESERVED"
	ListenerBinding      ListenerState = "BINDING"
	ListenerBound        ListenerState = "BOUND"
	ListenerPortConflict ListenerState = "PORT_CONFLICT"
	ListenerReleasing    ListenerState = "RELEASING"
	ListenerReleased     ListenerState = "RELEASED"
	ListenerUnknown      ListenerState = "UNKNOWN"
)

// RouteState is one exposure route.
type RouteState string

const (
	RoutePending    RouteState = "PENDING"
	RouteInstalling RouteState = "INSTALLING"
	RouteActive     RouteState = "ACTIVE"
	RouteDraining   RouteState = "DRAINING"
	RouteRevoking   RouteState = "REVOKING"
	RouteRevoked    RouteState = "REVOKED"
	RouteUnknown    RouteState = "UNKNOWN"
)

// GrantState is one kernel destination grant.
type GrantState string

const (
	GrantPending  GrantState = "PENDING"
	GrantVerified GrantState = "VERIFIED"
	GrantRevoking GrantState = "REVOKING"
	GrantRemoved  GrantState = "REMOVED"
	GrantUnknown  GrantState = "UNKNOWN"
)

// ApplyDesired returns the next desired state. An unlisted pair is rejected.
func ApplyDesired(from, to ExposureDesired) bool {
	switch from {
	case DesiredEnabled:
		return to == DesiredDisabled || to == DesiredDeleteRequested
	case DesiredDisabled:
		return to == DesiredEnabled || to == DesiredDeleteRequested
	default:
		return false
	}
}

// ApplyObserved returns whether the observed exposure transition is listed.
func ApplyObserved(from, to ExposureObserved) bool {
	switch from {
	case ObservedProvisioning:
		return to == ObservedListening || to == ObservedUnavailable || to == ObservedPortConflict || to == ObservedRecoveryRequired || to == ObservedClosing
	case ObservedListening:
		return to == ObservedActive || to == ObservedUnavailable || to == ObservedDraining || to == ObservedClosing || to == ObservedPortConflict || to == ObservedRecoveryRequired
	case ObservedActive:
		return to == ObservedListening || to == ObservedUnavailable || to == ObservedDraining || to == ObservedClosing || to == ObservedPortConflict || to == ObservedRecoveryRequired
	case ObservedUnavailable:
		return to == ObservedListening || to == ObservedActive || to == ObservedDraining || to == ObservedClosing || to == ObservedPortConflict || to == ObservedRecoveryRequired
	case ObservedDraining:
		return to == ObservedListening || to == ObservedUnavailable || to == ObservedClosing || to == ObservedRecoveryRequired
	case ObservedClosing:
		return to == ObservedClosed || to == ObservedRecoveryRequired
	case ObservedPortConflict:
		return to == ObservedListening || to == ObservedClosing || to == ObservedRecoveryRequired
	case ObservedRecoveryRequired:
		return to == ObservedProvisioning || to == ObservedListening || to == ObservedUnavailable || to == ObservedDraining || to == ObservedClosing || to == ObservedPortConflict || to == ObservedClosed
	default:
		return false
	}
}

// ApplyListener returns whether the listener reservation transition is listed.
func ApplyListener(from, to ListenerState) bool {
	switch from {
	case ListenerReserved:
		return to == ListenerBinding || to == ListenerPortConflict || to == ListenerReleasing || to == ListenerUnknown
	case ListenerBinding:
		return to == ListenerBound || to == ListenerPortConflict || to == ListenerUnknown
	case ListenerBound:
		return to == ListenerReleasing || to == ListenerPortConflict || to == ListenerUnknown
	case ListenerPortConflict:
		return to == ListenerBinding || to == ListenerReleasing || to == ListenerUnknown
	case ListenerReleasing:
		return to == ListenerReleased || to == ListenerUnknown
	case ListenerUnknown:
		return to == ListenerBinding || to == ListenerBound || to == ListenerPortConflict || to == ListenerReleasing || to == ListenerReleased
	default:
		return false
	}
}

// ApplyRoute returns whether the route transition is listed.
func ApplyRoute(from, to RouteState) bool {
	switch from {
	case RoutePending:
		return to == RouteInstalling || to == RouteRevoking || to == RouteUnknown
	case RouteInstalling:
		return to == RouteActive || to == RouteRevoking || to == RouteUnknown
	case RouteActive:
		return to == RouteDraining || to == RouteRevoking || to == RouteUnknown
	case RouteDraining:
		return to == RouteRevoking || to == RouteRevoked || to == RouteUnknown
	case RouteRevoking:
		return to == RouteRevoked || to == RouteUnknown
	case RouteUnknown:
		return to == RouteInstalling || to == RouteActive || to == RouteDraining || to == RouteRevoking || to == RouteRevoked
	default:
		return false
	}
}

// ApplyGrant returns whether the kernel grant transition is listed.
func ApplyGrant(from, to GrantState) bool {
	switch from {
	case GrantPending:
		return to == GrantVerified || to == GrantRevoking || to == GrantUnknown
	case GrantVerified:
		return to == GrantRevoking || to == GrantUnknown
	case GrantRevoking:
		return to == GrantRemoved || to == GrantUnknown
	case GrantUnknown:
		return to == GrantVerified || to == GrantRevoking || to == GrantRemoved
	default:
		return false
	}
}
