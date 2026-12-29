# Architecture — Phase 1.5 Direction

## Status

Phase 1.1 through Phase 1.4 decisions that were accepted as direction remain in force. Component boundaries, communication direction, privilege placement, and project-storage ownership are chosen. Phase 1.5 networking, service exposure, and firewall enforcement follow [ADR-0008](docs/adr/0008-networking-service-exposure-and-resource-management.md). That record is proposed for acceptance as V1 architectural direction. Resource budgets, the capacity ledger, and scheduling follow [ADR-0014](docs/adr/0014-resource-enforcement-and-scheduling.md), which is accepted for the M6 decisions it records. Accepting or restating the direction does not mean the guarantees have been proven.

ADR-0006 selects the restricted workload launcher and the broker-owned Docker Attach path. ADR-0007 selects project-owned storage, explicit bindings, mount verification, and recovery contracts. ADR-0008 selects project-owned networks, an independent exposure gateway, default-deny host policy, hybrid cgroups, and transactional admission. The first run of the ADR-0006 gates is `docs/qualification/m1-2026-11-27.md` and names a dirty worktree. The clean rerun passed and is recorded in `docs/qualification/m9b-2026-12-29.md`. The M5 storage gates are recorded in `docs/qualification/m5-2026-12-03.md`. The M7 guest checks are recorded in `docs/qualification/m7-2026-12-12.md`. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The stronger FR-84 no-misdelivery claim is not accepted. The VG-06 drift limits are recorded in ADR-0008 section 18.6. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`. Process-containment limits, and the ADR-0008 numerical defaults that ADR-0014 did not close, remain open. M6 is in V1. The M6 gates passed and are recorded in `docs/qualification/m6-2026-12-10.md`. M7 is complete. The closing run is `docs/qualification/m7-2026-12-12.md`. The M9a guest checks are recorded in `docs/qualification/m9a-2026-12-24.md`. That run closes M9a. M9b is complete. The closing run is `docs/qualification/m9b-2026-12-29.md`. The three termination durations are daemon configuration recorded in ADR-0002. The lab values are experimental and are not platform defaults. Those items are listed at the end.

ADR-0007's storage lifecycle is unchanged. Quotas and capacity accounting sit beside that lifecycle. They do not change who owns a `StorageResource`, who may write it, or when a writer is fenced.

## Core model

```text
Workspace
└── Project
    ├── StorageResource (project-owned, durable)
    │   └── StorageBackend object (resolved only by trusted code)
    ├── NetworkResource (project-owned logical network)
    │   └── NetworkInstance (physical bridge, generation-scoped)
    │       └── SubnetAllocation (host-scoped reservation)
    ├── ServiceDefinition (optional explicit declaration)
    ├── ServiceExposure (authorized exposure, independent lifecycle)
    └── Environments
        └── Environment
            ├── Configuration, resource budget, and lifecycle state
            ├── StorageBinding (explicit reservation)
            ├── NetworkBinding (explicit same-project membership)
            ├── Replaceable runtime grouping
            │   ├── Protected supervisor sidecar (control network only)
            │   └── Workload container
            │       ├── Restricted launcher
            │       ├── MountInstance (observed attachment)
            │       └── NetworkAttachment (observed membership)
            ├── Interactive terminal sessions
            └── Jobs (tracked executions)
```

A workspace organizes projects. A project owns durable `StorageResource` records, logical `NetworkResource` records, and zero or more environments. An environment is a long-lived logical execution context and the primary compute lifecycle unit. Its identity stays stable when either container in its runtime grouping is replaced, and it is distinct from both container IDs.

An environment reaches project data only through an explicit `StorageBinding`. It reaches a project network only through an explicit `NetworkBinding`. Replacing the runtime replaces observed `MountInstance` and `NetworkAttachment` records. It does not replace the `StorageResource` or the logical `NetworkResource`.

A job is a first-class child of exactly one environment. In V1 a job inherits that environment's authorized mounts, network membership, and resource envelope. Inheritance uses the budget and binding already admitted for the runtime. The job does not receive its own runtime, a second capacity allocation, its own network, or a per-job cgroup. At most one managed job is active in an environment. Interactive terminal sessions are a separate session model. A finished job leaves the environment running.

Host-scoped records sit outside the project tree. They include listener reservations, subnet allocations, capacity policy, and capacity observations. The protected control network is platform-owned. It is not a project `NetworkResource`.

## Component view

```mermaid
flowchart TB
  user["User / CLI / UI"]
  ssh["Owner SSH local forward"]

  subgraph trusted ["Trusted management boundary"]
    api["Control plane"]
    meta["Metadata store"]
    admit["Admission and capacity controller"]
    storageMgr["Storage manager"]
    netMgr["Network, service, and policy control"]
    worker["Execution worker / broker"]
    runtime["Container runtime and systemd"]
    fw["Privileged firewall installer"]
  end

  gateway["Unprivileged exposure gateway"]

  resource["StorageResource"]
  binding["StorageBinding"]
  netres["NetworkResource"]
  netbind["NetworkBinding"]

  subgraph grouping ["Environment runtime grouping"]
    sidecar["Protected supervisor sidecar"]
    workload["Workload container"]
    launcher["Restricted launcher"]
    mount["MountInstance"]
    attach["NetworkAttachment"]
  end

  user --> api
  ssh --> gateway
  api --> meta
  admit --> meta
  api --> admit
  storageMgr --> meta
  netMgr --> meta
  api --> binding
  api --> netbind
  binding --> resource
  netbind --> netres
  api <-->|"desired state and observations"| worker
  admit --> worker
  worker --> meta
  worker -->|"sole privileged runtime, mount, and network edge"| runtime
  worker --> fw
  worker -->|"verified route grant"| gateway
  runtime --> sidecar
  runtime --> mount
  runtime --> attach
  mount -->|"verified payload mount"| workload
  attach -->|"verified membership"| workload
  workload --> launcher
  gateway -->|"authorized TCP forward"| workload
  sidecar -->|"authenticated reverse gRPC on the control network"| worker
  worker -->|"broker-owned Docker Attach"| launcher
  fw -.-> gateway
  fw -.-> workload
```

The boxes inside the trusted boundary are responsibilities. This document does not require them to be separate operating-system processes. On a single host the control plane, admission controller, storage manager, network control, and worker may share a process. The exposure gateway is a separate unprivileged host process. The firewall installer is a narrow privileged helper under the broker's authority. Those choices are separate from the sidecar stream and from the Docker Attach session.

The control socket is the operator boundary. `aicd` creates it and sets mode 0660 in `cmd/aicd/main.go`. Membership in the socket's group is full control of environments, jobs, and storage.

Only the worker opens the privileged runtime edge, resolves a backend object to a host location, creates mounts, and creates or attaches managed networks. The sidecar's arrow is the management connection it initiates on the platform control network. The launcher arrow is the broker-owned Docker Attach session from ADR-0006. The gateway arrow is authorized TCP forwarding for a current route. It is not a management channel. That launch path is direction from ADR-0006. The M1 record is `docs/qualification/m1-2026-11-27.md` and names a dirty worktree. The clean rerun is `docs/qualification/m9b-2026-12-29.md`. The M7 network checks are recorded in `docs/qualification/m7-2026-12-12.md`. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`. Attach is not authorization, replay protection, or a durability guarantee. A route grant is not application authentication.

```mermaid
flowchart LR
  project["Project"]
  resource["StorageResource"]
  backend["StorageBackend"]
  environment["Environment"]
  binding["StorageBinding"]
  runtimeInst["RuntimeInstance"]
  mountInst["MountInstance"]
  operation["StorageOperation"]

  project --> resource
  project --> environment
  resource --> backend
  environment --> binding
  binding --> resource
  environment --> runtimeInst
  runtimeInst --> mountInst
  binding --> mountInst
  operation --> resource
```

`StorageResource` and `StorageBinding` are desired, durable records. `MountInstance` is what a particular runtime generation was observed to have attached. `StorageOperation` is the durable intent used to reconcile those records with Docker and the filesystem. Network, exposure, firewall, and capacity operations use the same shared lifecycle journal. They are not a second transaction system.

```mermaid
erDiagram
  PROJECT ||--o{ NETWORK_RESOURCE : owns
  PROJECT ||--o{ ENVIRONMENT : owns
  NETWORK_RESOURCE ||--o{ NETWORK_BINDING : authorizes
  ENVIRONMENT ||--o{ NETWORK_BINDING : declares
  NETWORK_RESOURCE ||--o{ NETWORK_INSTANCE : realizes
  NETWORK_INSTANCE ||--o| SUBNET_ALLOCATION : reserves
  NETWORK_INSTANCE ||--o{ NETWORK_ATTACHMENT : contains
  NETWORK_BINDING ||--o{ NETWORK_ATTACHMENT : permits
  RUNTIME_INSTANCE ||--o{ NETWORK_ATTACHMENT : uses
```

### Reverse gRPC path

The sidecar dials its assigned worker over the platform-owned control network. The worker hosts the endpoint. V1 does not require an inbound management listener on the sidecar. The launcher has no management TCP listener. After the stream is up, the worker sends authorized commands on that same connection, and the sidecar returns acceptance, lifecycle events, and execution evidence.

```mermaid
sequenceDiagram
  participant Sidecar as Supervisor sidecar
  participant Worker as Execution worker / broker
  participant Control as Control plane

  Sidecar->>Worker: Outbound authenticated gRPC on the control network, then register
  Worker->>Worker: Authenticate the per-runtime identity and check generation
  Worker-->>Sidecar: Authoritative session and session epoch
  Control->>Worker: Desired environment and job operations
  Worker->>Sidecar: Authorized commands on the established stream
  Sidecar-->>Worker: Acceptance, lifecycle events, execution evidence
  Worker->>Control: Observations committed as user-visible state
```

Registration carries `environment_id`, `runtime_instance_id`, `runtime_generation`, `supervisor_instance_id`, and a protocol version. Those values identify the runtime. They are not credentials. The worker authenticates a provisioned per-runtime identity and checks the claimed generation against trusted metadata.

Commands and events carry a stable `command_id` and, where relevant, `job_id`, `attempt_id`, `environment_id`, and `runtime_generation`. Supervisor acceptance, process launch, and process completion are separate observations. A repeated start for an attempt the supervisor already knows must not knowingly spawn a second execution of that attempt. When a launch result is ambiguous, the platform reconciles from evidence and leaves the command unrepeated.

Loss of the stream means the worker cannot currently see that sidecar. Job failure and environment shutdown require their own evidence. A managed job that has already launched continues while the sidecar and the workload execution path stay healthy, unless a previously accepted local timeout or cancellation deadline applies. While the stream is down, the sidecar admits no new externally controlled jobs. On reconnect it authenticates, takes a new session epoch, and reconciles the current attempt, any surviving execution journal, and log position before accepting new job commands.

The control-plane-to-worker transport is an implementation choice. On a single host they may share a process. That choice is separate from the sidecar stream. Workload networks do not carry this stream. Supervisors do not join workload networks, and workloads do not join the control network.

## Responsibilities

| Component | Responsibility |
| --- | --- |
| Control plane | Own durable desired state, storage and network authorization, exposure authorization, job admission, user-visible status, and reconciliation. Authorize platform operations. |
| Metadata store | Persist environments, jobs, attempts, control sessions, storage records, network records, service and exposure records, resource budgets and allocations, admission requests, generations, and operation progress across restarts. |
| Admission and capacity controller | Decide which valid pending start or resize may acquire single-host capacity. Reserve the full transient vector before external creation. It may be an internal module. A reservation is a planning commitment, not preallocated RAM or a CPU-cycle guarantee. |
| Storage manager | Trusted host logic for resource identity, backend mapping, provisioning, quarantine, quota commitments, and storage reconciliation. It does not run in the sidecar or the workload, and it does not accept caller-supplied host paths as authority. |
| Network, service, and policy control | Trusted host logic for logical networks, bindings, aliases, service catalog records, exposure authorization, and the desired firewall snapshot. It may be an internal module. It does not run a custom DNS server. |
| Execution worker / broker | Sole holder of privileged runtime authority on this host. Validate environment, runtime instance, generation, attempt, and operation scope, then create, start, stop, inspect, and remove containers and managed networks. Resolve backend objects, create mounts, and verify mounts, membership, cgroup limits, and firewall policy before job admission. Host the reverse gRPC endpoint and fence stale control sessions. Issue route grants to the gateway. |
| Privileged firewall installer | Apply, inspect, quarantine, and remove platform-owned policy under the broker. It is not a generic firewall shell, and it does not flush Docker-owned rules. |
| Container runtime and systemd | Docker is the accepted V1 runtime provider and the initial network backend. systemd owns parent slice properties. Docker, using the systemd cgroup driver, owns container scopes under an authorized `CgroupParent`. Cgroup gates are recorded in `docs/qualification/m6-2026-12-10.md`. Firewall gates for the M7 backend are recorded in `docs/qualification/m7-2026-12-12.md`. Attach gates are recorded in `docs/qualification/m9b-2026-12-29.md`. |
| Unprivileged exposure gateway | Forward authorized TCP bytes for a broker-verified route. Hold listener sockets, bounded buffers, and a dedicated identity. It has no Docker socket, no supervisor secrets, no arbitrary host-path access, and no freedom to choose an upstream. |
| Protected supervisor sidecar | Dial the assigned worker on the control network, register, and handle the job-control protocol for its own environment. Keep execution evidence and local journal state. Hold no unrestricted runtime socket, no arbitrary host-cgroup access, no workload-network membership, and no authority over other environments or project storage. |
| Workload container | Run project commands, interactive shells, services, and their child processes inside the verified mounts, network attachment, and resource envelope. Its effective PID 1 is the restricted launcher from ADR-0006. |
| Restricted launcher | Accept only the narrow broker protocol over the Attach session. It does not resolve storage locations, create mounts, select networks, or receive the Docker socket. It exposes no management TCP listener. |

The control plane is authoritative for user-visible state. The sidecar and the broker supply execution evidence. The sidecar does not own project authorization or global scheduling. Authenticating the sidecar does not replace the broker's operation checks. Kernel enforcement is separate from admission. The database is authoritative for desired authorization and intent, and it is not authoritative for physical state that has not been inspected.

## Trust boundaries

V1 targets owner-controlled projects on a self-hosted machine. The split keeps management credentials out of project processes and limits accidental interference between environments. Deliberately hostile code, kernel compromise, Docker-daemon compromise, and hostile host administration are outside this threat model. A protected sidecar, a firewall, and a cgroup ceiling are not a multi-tenant sandbox.

| Zone | What it holds |
| --- | --- |
| Control plane, admission, storage and network control, and worker/broker | Desired state, storage and network reservations, backend identity, capacity ledgers, the runtime administrative interface, firewall authority, and control-session authority |
| Privileged firewall installer | Narrow apply, inspect, quarantine, and remove operations for platform-owned policy |
| Unprivileged exposure gateway | Listener sockets, current route grants, and forwarded application bytes. No Docker socket, supervisor secrets, or arbitrary upstream selection |
| Supervisor sidecar | Per-runtime identity material, the control session on the control network, and job-control evidence for its own environment. An independent resource budget |
| Workload container and restricted launcher | Verified payload mounts, one verified workload-network attachment, and the environment's resource envelope |

The workload receives neither supervisor credentials nor platform-granted access to other environments. Credentials stay out of workload mounts, environment variables, process visibility, and logs. The sidecar receives neither the runtime administrative socket nor host administrative credentials. For the Docker candidate, that socket is the Docker daemon socket. The broker treats caller-supplied environment, runtime, and attempt identifiers as claims to check against trusted metadata. Physical names, labels, and IP addresses are discovery metadata. They are not credentials.

Workload containers run unprivileged by default, without the host network namespace or the host PID namespace, and with the minimum capabilities and mounts required for the environment. `CAP_NET_ADMIN`, `CAP_NET_RAW`, `CAP_SYS_ADMIN`, privileged mode, and arbitrary network-namespace or sysctl changes are prohibited. Supervisor and workload filesystems stay separate. Distinct PID namespaces are the intended default. A shared PID namespace would only expose processes; it would not authorize launching or signaling across containers.

Same-network peers can reach one another's listening ports. Membership is not per-port authorization and not application authentication. Loopback exposure and an SSH tunnel do not by themselves authorize a caller for a project. Authorized internet access permits data exchange. The platform does not promise domain allowlists, TLS inspection, or application-content control.

## Runtime ownership and persistence

Start, stop, and recreate coordinate the sidecar and the workload container together. Either container can be replaced without changing the environment's logical identity. Normal stop retires the sidecar and the workload. Keeping a stopped physical runtime is an optional optimization. Restarting it requires a fresh admission decision and revalidation. A retained live sidecar, and any unresolved effect, stays charged.

Project-owned `StorageResource` data remains after replacement of either container, after environment stop, and after environment deletion. Those operations do not delete the resource. Live process memory and undeclared container writable-layer data are discarded when the runtime is replaced. The platform does not promise application-level transactions, automatic rollback, or consistent application data after a crash or forced stop.

Clearing a binding reservation in the database does not, by itself, remove a mount a runtime already holds. Physical access ends when the broker retires that runtime and records verified detachment. Until then the reservation stays, including while the environment is stopped.

The same split applies to networks and exposure. A logical network, a binding, a stable alias, a subnet reservation, and a listener reservation can outlive the runtime. An attachment, a service endpoint, and a gateway route cannot. A missing bridge is loss of a physical realization. It is not, by itself, loss of user data. A missing `StorageResource` is. The platform must not invent an empty resource to fill that gap.

CPU, memory, PID, and swap ceilings are specified in the resource section. Per-job cgroups, and reliable termination of descendants that leave a process group on purpose, remain deferred. Process groups alone are not an adversarial containment boundary.

## Session ownership

Each runtime instance has one authoritative control session. The worker assigns a `session_id` and a durable, monotonically increasing `session_epoch`. A valid replacement session supersedes the older epoch. The sidecar rejects commands bound to an obsolete epoch, and the worker ignores stale mutation reports.

V1 assigns one worker to a runtime. One privileged broker per managed daemon serializes conflicting external effects. Session fencing and broker-side validation both apply: fencing alone cannot stop an obsolete worker process from making runtime calls. Replacing that broker fences the old authority and resolves operations already issued. A database lease cannot revoke a Docker credential or cancel an in-flight external request by itself.

Re-registration reconciles attempt identity and available execution evidence before any new job command is issued. A supervisor that cannot reconnect stays inside its existing permissions and has no unauthenticated management fallback.

The stream is authenticated and encrypted. Mutual TLS is the leading way to provision the per-runtime identity. Certificate issuance, rotation, and whether every deployment must use mutual TLS remain open.

Log bytes use a separate stream or a resumable retrieval protocol with offsets. Bounded log buffering must leave cancellation and control messages responsive. The platform defines backpressure, bounded spooling, or truncation explicitly and records truncation. Disconnected clients do not accumulate an unlimited backlog, and bulk output is not stored in SQLite. Heartbeat loss has the same meaning as stream loss: visibility is gone, and job or runtime outcome is unchanged until observed.

## Network ownership

ADR-0008 is the network contract. The entities are:

| Entity | Meaning |
| --- | --- |
| `NetworkResource` | Stable project-owned logical network. Owner, kind, connectivity profile, backend, desired specification generation, and lifecycle are immutable in the ways the ADR fixes. The logical network survives a safe physical recreation. |
| `NetworkBinding` | Same-project environment membership. It has its own generation and reservation and persists across ordinary stop and recreate. |
| `NetworkInstance` | Physical realization: specification generation, instance generation, Docker network ID, daemon identity, subnet and gateway, specification hash, and observed state. |
| `NetworkAttachment` | Observed or potentially effective endpoint, bound to the binding, network instance, and runtime generations. It records Docker endpoint evidence and the time it was verified. |
| `NetworkBackend` | Typed provision, inspect, prepare-attachment, remove, and list interface. The initial adapter is a Docker user-defined bridge. |
| `SubnetAllocation` | Host-scoped durable CIDR reservation owned by one network instance. |
| `NetworkOperation` | Typed durable operation in the shared lifecycle journal. |
| `NetworkAliasReservation` | Primary stable DNS label for a logical-network binding. It stays reserved while the environment is stopped or the binding is revoking. |
| `ServiceDefinition` | Optional explicit declaration: stable service identity, port, transport or application protocol, optional health configuration, and generation. |
| `ServiceEndpoint` | Observation tied to the definition, a verified attachment, current generations, address and port, and health evidence. |

A `PRIVATE` network has at most one non-removed environment binding. A `SHARED` network has multiple explicitly authorized bindings in the same project. A connected environment gets a private project-owned network unless a shared network is intentionally configured. V1 permits one reserved workload binding for a connected environment, and exactly one for a ready connected runtime. `OFFLINE` uses Docker `none` and has no workload attachment. Revoking and unknown bindings keep their reservations.

The connectivity profile belongs to the logical network: `INTERNAL` or `INTERNET_ENABLED`. Offline is an environment mode, not a third profile mixed into a bridge. One bridge does not mix egress profiles, because members can relay traffic. Multiple workload network attachments are deferred. Host networking, arbitrary drivers, uncontrolled attachment, automatic Docker port publishing, and arbitrary driver options are prohibited.

Network membership allows peer connectivity. It is not fine-grained service or port authorization. A separate bridge is not a complete security boundary until host policy is enforced.

### IPAM, attachment, and fencing

The administrator configures IPv4 address pools. The platform allocates non-overlapping subnets to network instances. Docker assigns dynamic endpoint addresses. A fixed `/26` prefix is an illustrative hypothesis, not a mandatory size or a host-scale promise. Static endpoint addresses, IPv6 networking, in-place subnet resize, and multi-host drivers are deferred.

Before allocation, ranges are normalized and compared with platform reservations, Docker IPAM, relevant host addresses and routes, LAN and VPN networks, and the control-network range. Overlapping intervals are rejected. Equal CIDR text is not the only check. Address capacity, bridge capacity, and endpoint-slot capacity are tracked separately. Address space on paper is not operational capacity.

A subnet moves `RESERVED -> ALLOCATED -> RELEASING -> RELEASED`. An ambiguous effect becomes `BLOCKED` and stays occupied. Release waits for physical retirement, endpoint and route cleanup, firewall and connection-tracking reconciliation, and resolution of conflicting operations. A later route or VPN conflict degrades the affected network, denies new admission, and quarantines it when security is at risk. A running network is not silently renumbered.

A network moves `ALLOCATING -> PROVISIONING -> READY`. Ambiguous outcomes are `RECOVERY_REQUIRED`. Drift is `DEGRADED`. Deletion is `DELETE_REQUESTED -> DELETING -> DELETED` only after dependencies are gone. `READY` requires logical validity, physical identity and configuration, and verified policy. The stable operation identity, physical instance identity, subnet reservation, and specification hash are persisted before Docker create. A lost create response is reconciled by inspecting the exact candidate. A duplicate or mismatched candidate blocks the operation.

Attachment intent carries the current binding, physical-network, and runtime generations and is committed before container creation. Membership is configured at create. The platform does not start arbitrary code on a default network and attach it later. A bootstrap guard denies unknown endpoints, including during launcher startup. Effective membership, addresses, and the host endpoint are inspected, verified policy is installed, and only then is workload admission opened.

An attachment moves `PREPARING -> CREATING_RUNTIME -> VERIFYING -> ATTACHED -> DETACHING -> DETACHED_VERIFIED`. `UNKNOWN` blocks conflicting reuse. Binding revocation increments the generation, rejects new effects, and keeps the reservation until the old runtime, established access, and outstanding actions are fenced. V1 changes to binding or profile use controlled runtime or network replacement. Restrictive quarantine happens first. Arbitrary live attach and detach are not supported. A stopped container that could restart with the old attachment is retired or permanently fenced before membership is released.

Deletion rejects new bindings first. It requires no retained bindings, potential attachments, or conflicting operations. Gateway routes are revoked, physical identity is verified, the network is removed, absence and policy cleanup are verified, and only then is the subnet released. A missing network may be recreated only after the old realization is fenced, with a new instance generation and with endpoint and route invalidation.

## Service discovery

V1 uses Docker embedded DNS, normally `127.0.0.11` on user-defined networks, with broker-managed aliases and a lightweight SQLite catalog. There is no external registry, custom DNS server, DNS SRV scheme, replica routing, or load balancer.

One primary alias per connected environment serves several declared services by port. A declaration does not launch a process, open a firewall path, grant peer access, or publish a host port. Arbitrary listening sockets are not automatically exposed.

Alias labels are conservative DNS labels: lowercase, 1–63 characters, starting with a letter, ending alphanumeric. Infrastructure names and prefixes stay reserved, including `localhost`, `host`, `gateway`, `docker`, `platform-*`, `broker`, `control-plane`, and `supervisor`. Uniqueness includes revoking reservations and names Docker registers automatically. Display names are separate. An alias stays reserved across stop and recreate. Rename and release are explicit and fenced. An old alias is not automatically given to an unrelated environment.

Runtime state, endpoint verification, and application health stay separate. A current endpoint's probe observation is `UNKNOWN`, `READY`, or `UNHEALTHY`, as ADR-0008 section 18 records. `UNBOUND` and `STOPPED` remain catalog states when no current endpoint exists. DNS existence or a running container does not prove that an application listens. A TCP handshake and a configured HTTP success are both valid successes toward `READY`. Observations expire. Stale health evidence is not authorization. Health does not control Docker DNS publication and does not quarantine a network.

TCP probes and optional HTTP probes are V1 targets. Probes use a restricted identity and egress, a broker-verified endpoint, and bounded time and response size. They do not follow arbitrary redirects or choose arbitrary host destinations. Image health checks stay disabled unless their credentials, timing, and admission behavior are qualified.

Replacement is break-before-make. Old service endpoints and exposure routes are invalidated, the old runtime is retired, the old advertisement is verified absent, and outstanding operations are resolved. The logical alias reservation is retained. The new runtime is then attached and verified. An unknown old advertiser blocks replacement. A stable alias does not mean seamless connections or zero downtime. Clients re-resolve and reconnect. A reassigned address may reach a different peer inside the authorized domain. Application authentication, such as a verified TLS identity, is required where identity matters. The platform cannot promise that arbitrary client caches never misdeliver. Gateway routing uses the stricter contract below and does not treat DNS as identity.

## Service exposure

The primary exposure mechanism is an independent unprivileged host-side TCP gateway. Docker port publishing is not the primary mechanism. Exposure lifecycle is independent of container creation. The gateway forwards bidirectional streams with bounded buffers, connect and idle deadlines, half-close, connection accounting, and cancellation. Raw TCP, HTTP and HTTPS passthrough, WebSocket, database protocols, and gRPC over TCP are in scope because they are TCP. UDP and QUIC are deferred.

| Entity | Meaning |
| --- | --- |
| `ServiceExposure` | Project-scoped authorized service reference, mode, scope, desired state, and generation. |
| `ListenerReservation` | Host-wide transport, bind-address, and port reservation. It is independent of runtime lifetime. |
| `ExposureRoute` | Current verified endpoint plus service, exposure, binding, network, runtime, and route generations, and the gateway session epoch. |
| `GatewayDestinationGrant` | Broker-authorized kernel permission for the current endpoint, port, interface, and route. The user does not select a raw destination. |

V1 mode is `TCP_FORWARD`, `LOCAL_ONLY`, bound to IPv4 `127.0.0.1`. Remote owner access uses existing SSH local forwarding to that listener. The port pool is required daemon configuration, and explicit approved ports are allowed. The lab fixture is ports 20000–29999. That range is not compiled in. Public bind, IPv6 listeners, native tunnels, and authenticated HTTP previews are deferred. Loopback is not authentication. SSH access and destination permission are administered separately. An arbitrary SSH user is not automatically project-authorized.

The listener is reserved in a short database transaction, the socket is bound and retained, the address is verified, the current route is activated, and the observed state is recorded. Socket-sharing settings that let another listener steal traffic are not used. The kernel bind is the final authority. A published port stays stable until an explicit change or deletion. If a crash lets another host process claim the port, the state is `PORT_CONFLICT`. The port is not silently reassigned.

Desired exposure state is `ENABLED`, `DISABLED`, or `DELETE_REQUESTED`. Observed states include `PROVISIONING`, `LISTENING`, `ACTIVE`, `UNAVAILABLE`, `DRAINING`, `CLOSING`, `CLOSED`, and `RECOVERY_REQUIRED`. A stopped service may keep its listener reservation. With no valid route, raw TCP closes promptly. A future HTTP mode would return 503. Traffic never falls back to another endpoint. Deletion releases the port only after listener and connection cleanup, and that cleanup is independent of service or environment deletion.

### Route retirement

The gateway receives a broker-verified route grant. Validity includes the installation epoch, gateway session, exposure, service, binding, network, and runtime generations, and the current verified endpoint. Control messages are authenticated. Stale epochs are rejected. Operations are idempotent, and grants are bounded and renewable. The kernel output path for the gateway identity is limited to the current destination set.

A generation check immediately before dialing does not remove address-reuse races. Coordinated retirement follows this order.

```mermaid
sequenceDiagram
  participant Store as Metadata store
  participant Broker as Execution broker
  participant Gateway as Exposure gateway
  participant Old as Old runtime

  Store->>Store: Commit retirement intent and close new route installation
  Broker->>Gateway: Synchronize acquisition and revocation
  alt Planned retirement
    Gateway->>Gateway: Drain existing sessions within the explicit deadline
  else Emergency or security revocation
    Gateway->>Gateway: Deny traffic and force-close immediately
  end
  Broker->>Gateway: Verify that routes, dials, connections, and grants are gone
  Broker->>Old: Retire the endpoint only after conflicting reuse is safe
```

The drain deadline is required daemon configuration. The lab fixture is 10 seconds, and it is not a platform default. If gateway revocation is uncertain, the gateway is physically terminated or fenced and its connections are verified gone, including inherited descriptors, before reuse. Grant expiry limits stale authority. It is not proof of physical fencing. Broker loss expires grants and bounds connection cleanup. A gateway restart uses a new session epoch, revalidates endpoints, and reacquires listeners. It does not restore a stale route table. Workloads do not need to restart only because the gateway crashed.

Docker-managed dynamic addresses can be released and reused before the platform observes it. Address and port grants alone cannot authenticate a runtime. Periodic reconciliation and short leases reduce that race and do not eliminate it. Managed retirement safety is mandatory. Unconditional identity-safe routing is not claimed. If a deployment requires a stronger no-misdelivery guarantee and the qualification does not demonstrate it, that exposure configuration is blocked or the contract is narrowed.

A future HTTP mode keeps this authorization and route lifecycle and uses an established proxy library. Public exposure requires a separate threat review. It is not part of V1.

## Firewall enforcement

Netfilter is the enforcement substrate. Docker remains responsible for bridge mechanics, NAT, and its own filtering. The platform adds restrictive controls. It does not flush or replace Docker-owned or host-owned rules. The qualification target is Docker's established iptables backend, using iptables-nft, plus independent platform nftables tables and a minimal bridge-family guard. Kernel, Docker, firewall tools, and the host configuration are pinned. An iptables-only integration using `DOCKER-USER`, or Docker's native nftables backend, can be qualified separately. Neither is a silent downgrade. Conflicting firewall managers are not mixed. The first tests run in a dedicated Linux VM. A pre-implementation run is recorded in `docs/qualification/m7-gate-a-2026-12-10.md`. It does not accept the candidate.

| Path | OFFLINE | INTERNAL | INTERNET_ENABLED |
| --- | --- | --- | --- |
| Own loopback | Allow | Allow | Allow |
| Authorized peers on the same network | No | Allow | Allow |
| Internal service DNS | No | Allow | Allow |
| External DNS forwarding | Deny | Deny | Approved upstream path |
| Workload-initiated public internet | Deny | Deny | Policy-controlled |
| Host management, other managed networks, private LAN and VPN | Deny | Deny | Deny by default |
| Explicit gateway-originated exposure and replies | Deny | Allow | Allow |
| Unsolicited routed ingress | Deny | Deny | Deny |

`INTERNAL` uses Docker's internal-network setting plus platform restrictions. Inbound exposure or peer relaying means it is not absolute information-flow isolation. `INTERNET_ENABLED` is the practical connected development profile. It is not unrestricted host access. ADR-0008 section 18 is the egress contract: public IPv4 TCP 80 and 443, an approved DNS path, and no external ICMP. TCP 22, TCP 25, and UDP 443 are denied for external traffic. Same-bridge peers are not limited to those ports. The older optional-TCP-22 wording and the bounded-ICMP wording are historical. Other ports and QUIC stay denied unless later authorized. Those choices are not a package-compatibility guarantee.

Host `INPUT` denies workload-initiated access to host services, including the bridge gateway, management listeners, and exposure control listeners. Host `FORWARD` enforces profile, interfaces, destination class, cross-network denial, and unsolicited-ingress denial, and it keeps Docker's restrictions. Host `OUTPUT` restricts the gateway and health-probe identities to current grants and required control or reply traffic. The bridge denies unknown endpoint membership, unsupported IPv6, and unauthorized peer paths, including sidecar-to-sidecar traffic, and allows required IPv4 and ARP. Source address and MAC are validated where the kernel support exists. DNS forwarding is enforced even when infrastructure, rather than the workload, emits the query.

Classification uses verified topology, endpoint identity, address, port, and direction. Post-NAT and original destinations are classified where translation matters. Managed workloads do not publish Docker ports. Hard deny and quarantine sit before permissive stateful rules. Protected destinations include private, loopback, link-local, shared, and relevant non-global special-purpose IPv4 ranges, managed and control subnets, host addresses, LAN and VPN routes, and administrator-protected destinations. Projects cannot remove that protection. Publicly numbered private infrastructure is classified by route and uplink as well as by address block.

Embedded DNS on internal networks is a required gate, including the class of failure illustrated by CVE-2024-29018. If an external query can leave an internal profile, that profile is blocked or an explicitly qualified internal-only resolver is used. The isolation rule is not weakened to make the test pass. Internet-enabled networks use an approved upstream resolver. Direct external DNS is restricted. DNS-over-HTTPS inside permitted HTTPS is not generally prevented, and the platform must not claim that it is. IPv6 allocation is disabled for managed workloads, unsupported IPv6 is denied on host and bridge paths, and the gateway binds IPv4 loopback only. Unrelated host IPv6 is not globally disabled.

The control network allows sidecar-initiated authenticated reverse gRPC to the broker's dedicated endpoint, and the replies. It denies other host services, the internet, workload networks, and sidecar-to-sidecar traffic. ADR-0004 and ADR-0005 session fencing still apply. There is no workload control listener.

`NetworkPolicy` is the authorized profile, ports, DNS and exposure policy, and generation. Host protected-destination rules are administered separately. `PolicyInstance` binds that policy to the physical network generation, host boot identity, compiler and backend version, desired and observed hashes, and verification time. The compiler is deterministic over one consistent snapshot. Stale snapshots are rejected. A failed atomic update keeps the previous safe state or quarantines. Bootstrap deny is installed before a managed runtime can start or restore. Unknown managed bridge or endpoint traffic is denied. During startup only the trusted launcher is allowed until membership and policy are verified. Prefer no autonomous container restart and no Docker live-restore in the qualified V1 profile. Daemon absence is not runtime absence.

Live changes cover destination grants, emergency quarantine, and restrictive host policy. A material profile change uses generation-fenced replacement, and tightening takes effect before lengthy recreation. Quarantine overrides established connection-tracking flows. Stale flow state is resolved before address or subnet reuse. Connection tracking is not flushed host-wide.

On boot, daemon restart, route change, policy drift, or a stale observation, affected admission closes, routes are revoked, and the surviving guard quarantines until reconciliation finishes. If the guard cannot be established, affected runtimes are terminated or fenced through trusted external authority. Drift detection is not retroactive prevention against a hostile administrator who removes policy out of band.

## Resource enforcement

The qualified deployment uses unified cgroups v2, rootful Docker, and the existing user-namespace policy. The platform requests systemd-owned parent slice properties. Docker and runc manage container scopes with the systemd cgroup driver and an authorized `CgroupParent`. The broker does not write Docker-owned child settings independently. Workloads do not receive writable cgroup control.

```text
Host and effective ancestor limits
  platform.slice
    platform-control.slice        broker, controller, gateway, bounded supervisors
    platform-workload.slice       aggregate managed workload ceiling
      platform-workload-p123.slice
        docker-<runtime-id>.scope
      platform-workload-p456.slice
        docker-<runtime-id>.scope
```

Protected sub-pools may be further units under the control slice. Docker, containerd, and runtime helpers are accounted for even when they sit outside these slices. Parent membership and effective ancestor limits are validated. The environment budget is durable. The cgroup realization is runtime-scoped. Jobs, terminals, background processes, and threads share that runtime budget. Per-job cgroups remain deferred. A future delegation has to respect the cgroup rule against processes in a parent that also has children, and it has to place the job before arbitrary code can fork.

ADR-0014 adopts this hierarchy and supersedes the ADR-0005 and ADR-0006 sentences that left enforcement to the container runtime alone. systemd owns the parent slices and is driven through its D-Bus API. Docker owns the container scope under a `CgroupParent` derived from the internal project id. The broker verifies the kernel files and does not write a Docker-owned cgroup. A missing mandatory controller or a wrong parent closes job admission and keeps the reservation. The environment remains the budget owner. Per-job cgroups stay deferred. The sidecar is charged to the control slice.

| Mechanism | V1 contract |
| --- | --- |
| CPU quota | Mandatory finite runtime, project, and workload-pool ceilings. This is CPU time, not dedicated cores. |
| CPU weight | Relative sibling priority. No guaranteed minimum. |
| CPU placement | Optional administrator policy. No exclusive-core guarantee. Ordinary real-time scheduling is prohibited. |
| Memory | Mandatory finite runtime, project, and pool ceilings. The charge includes cache and other accounted usage. |
| `memory.high` | Optional reclaim threshold where the parent configuration is qualified. Docker memory reservation is not assumed to set it. |
| `memory.low` and `memory.min` | Bounded reclaim protection for critical infrastructure, subject to ancestors and system capacity. |
| Swap | No additional workload swap by default. A bounded allowance exists only if qualified. Docker memory-plus-swap is not assumed to equal the raw cgroup value. |
| PIDs | Mandatory finite task ceilings at runtime and aggregate levels. New task creation can fail without killing existing tasks. |
| Block I/O | Optional qualified capability. The real device identity and both direct and buffered I/O have to be verified. |
| Network bandwidth | Optional shaping on a verified host-side endpoint, retired with that endpoint. Per-project QoS and eBPF are deferred. |

Example Docker inputs in ADR-0008 are illustrations, not production defaults. A missing mandatory controller, or a mismatch between requested and effective limits, blocks readiness. Optional limits are reported as unsupported until qualified. They are not described as enforced.

CPU throttling is not automatically job failure. A cgroup-local out-of-memory kill of one process does not prove that every task is gone. A confirmed runtime out-of-memory condition closes job admission and starts reconciliation. The runtime is retired if reliable supervision cannot be restored. `memory.oom.group` is investigated only through a qualified mechanism. The sidecar sits outside the workload budget and is still exposed to host-wide pressure. Global out-of-memory recovery is not disabled.

Existing job terminal states stay. Evidence-based reasons include `MEMORY_OOM`, `PID_LIMIT`, `DISK_QUOTA_EXCEEDED`, `DISK_FULL`, `RESOURCE_LIMIT_REVOKED`, and `UNKNOWN_TERMINATION`. Exit status 137 alone is not proof of an out-of-memory kill. An ambiguous job is not blindly replayed.

Cancellation cannot depend on spawning `docker exec` when the PID budget is full. A healthy launcher uses its existing signaling channel. Otherwise termination is external and Docker-managed. Host `cgroup.kill` is an emergency research path after identity and ownership are qualified. Sidecars do not receive arbitrary cgroup authority. The scope is retired and absence of execution is verified before capacity is released. This does not adopt the deferred host-namespace launch path from ADR-0005.

### Storage capacity

ADR-0007 remains authoritative for durable ownership, mount mode, and writer fencing. A byte or inode quota is not an I/O throughput guarantee. An I/O rate limit does not prevent eventual disk exhaustion. A quota does not authorize sharing writable data.

ADR-0014 enforces XFS project quotas on each host-directory storage resource. Each resource has one quota id, and that id is never reused. Project and host totals are ledger sums, because those quotas are not a hierarchy. The reservation survives stop and recreate and is released only after verified deletion. Container writable layers, Docker images, container logs, temporary files, and metadata on a shared filesystem are outside the quota. M6 does not claim host-wide storage protection while those paths are uncovered. Free blocks and inodes are monitoring signals, not enforcement. The quota gates passed and are recorded in `docs/qualification/m6-2026-12-10.md`.

A strict storage-containment claim requires verified quotas on every supported write path. An unsupported backend may be offered only as an explicitly authorized monitoring-only development configuration, with the reduced guarantee disclosed. I/O limiting depends on the real device and writeback behavior. Page charges and delayed writeback can remain after a task exits.

Protected infrastructure pools for the broker and controller, supervisors, gateway, and maintenance are separate from the workload pool. Docker, containerd, SQLite, firewall, and storage-recovery paths are protected. Aggregate workload ceilings, conservative admission, finite trusted-component budgets, suitable reclaim protection, and CPU priority are required. They do not establish absolute survival against arbitrary host processes or kernel-wide failure.

`ResourcePolicy` holds permitted limits and defaults. `ResourceBudget` stores the project or environment generation and integer CPU, memory, swap, task, and optional qualified I/O or network limits. Persistent disk quotas stay on storage resources. `ResourceAllocation` commits start capacity. `ResourceEnforcementInstance` binds observed limits and cgroup identity to the runtime generation, budget generation, boot and installation identity, and parent hierarchy.

Observations carry timestamps and generation or boot identity. Stale samples are discarded. Pressure stall information is a signal, not a reservation. Live CPU quota or weight changes, and authorized memory increases, reserve before the increase and verify after the apply. Memory decreases below current usage, PID reductions, swap changes, and parent changes require quiescence or recreation where the kernel requires it. A lower limit does not instantly destroy extra tasks. Intent is persisted first. During an ambiguous update the conservative commitment is kept. A reduction is released only after enforcement is verified.

## Admission and scheduling

Admission and kernel enforcement are separate. The internal single-host scheduler chooses which valid pending start or resize may acquire capacity. There is no distributed placement, migration, or ordinary preemption.

ADR-0014 divides the host into configured headroom, a control-plane budget, and a managed workload budget. Sidecars are charged to the control budget. The gateway allowance is reserved there and the gateway process joins the control slice in M8. Headroom covers the operating system and processes the platform does not place in `platform.slice`, including dockerd and containerd when they sit outside it. Git imports stay uncharged. Allowance sizes are required configuration and have no compiled value. The five named pools in ADR-0008 §9.1 are superseded by this split.

| Resource | Admission rule |
| --- | --- |
| CPU request | The sum of requests fits the request pool. The request is at most the limit. There is no minimum CPU guarantee. |
| CPU limit | The sum of limits is at most the configured overcommit factor times the pool quota. The kernel parent ceiling stays fixed. ADR-0014 sets the first experiment at 1.0. The candidates 1.25, 1.5, and 2.0 are not approved. M6 uses the environment's existing CPU limit and does not add a separate CPU request. |
| Memory | Reserve the full hard limit. Managed workloads are not intentionally overcommitted. Low observed usage does not free the reservation. |
| Swap | Reserve the full approved allowance. The default allowance is zero. |
| PIDs | Reserve the full task limit. No intentional overcommit. |
| Durable disk and inodes | Reserve quota commitments for their lifetime in qualified strict mode. |
| Ephemeral disk and inodes | Reserve runtime and operation growth until the physical object is gone. |
| Subnets, network slots, aliases, host ports | Explicit discrete reservations. Docker, IPAM, and the kernel bind remain authoritative for the physical outcome. |
| Gateway connections, file descriptors, connection tracking | Bound live consumption where it can be enforced. Shared host pressure is monitored. Per-project connection-tracking isolation is not guaranteed. |
| I/O and network rate | Qualified ceilings where supported. Not a guaranteed minimum. |

For the set of non-released allocations, including preparing, retiring, and unknown scopes, under a stable policy:

```text
sum(memory_max)  <= workload_memory_pool
sum(swap_max)    <= workload_swap_pool
sum(pids_max)    <= workload_pid_pool
sum(cpu_limit)   <= overcommit_factor * workload_cpu_quota_pool
```

The same shape applies to configured project aggregates. Protected infrastructure is accounted separately. An individual CPU ceiling cannot exceed its own ceiling or an ancestor ceiling. These invariants do not make the host immune to host-wide memory pressure, kernel overhead, or an external capacity reduction. If capacity shrinks below existing commitments, the host is marked `OVERALLOCATED`. Increases are rejected. Cleanup remains allowed. Recorded commitments are not silently lowered.

Filesystem capacity is tracked per backing filesystem. When accounting starts from observed free space, unwritten reserved growth is subtracted, and bytes already on disk are not counted twice. Compression, reflinks, sparse files, and delayed allocation are backend-specific. No guaranteed storage capacity is claimed without verified backend enforcement. Deleted objects, logs, image layers, and backups stay charged until their cleanup policy releases them. Persistent storage bindings, logical networks, subnets, and exposure ports can remain reserved while execution is stopped. An attachment slot is a separate transient commitment from its subnet.

Scheduling is weighted dominant-resource fairness over charged reservations, as ADR-0014 defines it. Each project queue is strict FIFO. The scheduler does not pass a queue's own head. Bypass, aging, and preemption are deferred. Shares use the host admission pools, and project hard budgets are a separate filter. A waiting request that fits an empty pool but not the current charges is `WAITING_CAPACITY`. A request that cannot fit an empty pool is `UNSCHEDULABLE`. There is no bound on waiting, and the classical DRF bound is not claimed for indivisible long-lived environments. Queued work does not hold a partial transient allocation. A canceled waiting request holds no charge.

Requests are classified `UNSCHEDULABLE`, `WAITING_CAPACITY`, `WAITING_DEPENDENCY`, `WAITING_PRESSURE`, admitted or provisioning, or canceled or failed, with structured reasons. Desired state and budget generation are revalidated while queued. Obsolete requests are canceled. One pending start is allowed per environment, with an idempotency key and a request fingerprint. Queue and API rates are finite. Cancellation, fencing, and recovery do not wait behind ordinary starts and do not require a fresh workload slot.

Job admission is separate. A managed job on an already running environment inherits that runtime's budget. It requires a current runtime, verified enforcement, mounts, and network policy, a healthy control path, open admission, and no conflicting active managed job. Critical pressure can close new job admission without stopping background services.

Host health uses fresh observations bound to generation and boot identity: effective limits, available memory, pressure stall information, out-of-memory counters, disk and inode floors, connection tracking, infrastructure usage, and route and policy health. Usage is a second gate, not a substitute for reservations. `NORMAL` allows ordinary admission. `PRESSURED` pauses new environment starts. `CRITICAL` blocks new workload admission and keeps cancellation, cleanup, and recovery running. `UNKNOWN` fails closed for new environment starts. `OVERALLOCATED` remains the mark for a shrunk pool. Thresholds, the sample interval, and the recovery duration are required configuration with no compiled value. High CPU utilization alone is not an emergency.

Reclamation order is backpressure, pausing optional maintenance, removing verified unused ephemeral and cache objects and expired output under the retention policy, asking the owner to stop environments, and then emergency audited containment when platform recovery itself is threatened. Ordinary eviction, preemption, and deletion of durable project storage, Git history, or backups are not used. Low CPU usage does not mean an environment is idle or disposable.

A runtime is ready for workload admission only when storage, network, firewall, and resource enforcement have been verified, the launcher is ready, and the allocation is current and authorized. A request may be admitted only when policy is valid, generations are current, dependencies are ready, host and project capacity fit, infrastructure fits, health evidence is fresh, and the previous runtime is fenced. Those are logical gates. They are not one atomic commit across SQLite, Docker, systemd, the firewall, and the gateway.

## Shared lifecycle and recovery

SQLite WAL, `synchronous=FULL`, and foreign keys are the metadata baseline from ADR-0007. Composite same-project foreign keys constrain network, binding, service, and exposure references. The database enforces private membership, one reserved workload binding, a unique normalized alias per logical network, backend identity per daemon epoch, non-overlapping subnet ranges, a unique reserved IPv4 loopback TCP listener, one current route per exposure, and one conflicting start per environment. Revoking and unknown reservations are included. Deletion of referenced objects is restricted. Tombstones, stable IDs, operation fingerprints, and generation checks remain. Write transactions are short and serialized. They are not held across Docker, systemd, filesystem, firewall, or gateway I/O.

```mermaid
flowchart TD
  A["Durable request"] --> B["Validate dependencies and prepare under the maintenance budget"]
  B --> C{"Eligible and host healthy?"}
  C -->|No| Q["Wait or reject with a structured reason"]
  C -->|Yes| D["Atomic admission allocation and startup intent"]
  D --> E["Verify parent budgets and the bootstrap policy"]
  E --> F["Create sidecar and workload with the launcher gate closed"]
  F --> G["Verify limits, mounts, network, policy, and control identity"]
  G --> H{"Current generations and health permit admission?"}
  H -->|Yes| I["Commit ready and open job admission"]
  H -->|No or unknown| J["Contain and reconcile"]
  J --> K["Verified cleanup before release"]
```

No external side effect precedes the committed intent. Ambiguous responses are reconciled. An allocation moves `RESERVED -> PROVISIONING -> ACTIVE -> RELEASING -> RELEASED`, and `RECONCILING` or `BLOCKED` keeps the commitment. A heartbeat or a timeout does not release it. A resize reserves increases first and releases reductions only after verification.

Retirement closes job and service admission, revokes or drains exposures, quarantines when required, and then cancels managed work under ADR-0002 and ADR-0006. Remaining unmanaged workload processes are terminated. The old runtime and sidecar are retired. Outstanding create, start, and attach operations are resolved. Storage fencing, network endpoint and alias retirement, and resource-scope retirement are verified before a conflicting generation is authorized. Transient compute, supervisor, and attachment commitments are released only with evidence that the scope and its restart authority are gone. Ephemeral disk stays charged until its backend object is gone. Persistent storage, network, alias, subnet, and listener reservations stay. Residual writeback remains visible to the health gate.

On controller restart, admission closes. Boot and installation identity, qualified host policy, and the bootstrap guard are verified. Committed allocations and intents are loaded. Docker, systemd, cgroups, routes, firewall, gateway listeners, networks, subnets, and storage objects are inspected. Candidates match on identity and generation. Name, label, or address alone is not adoption. Unknown commitments stay blocked. Queues are reconstructed and ledgers recomputed. Admission reopens only when the relevant health and invariants hold. A missing observation is not proof of absence. A gateway crash and a port conflict are recovered independently of the workload process.

After the ADR-0007 backup restore, a new installation epoch fences prior workers, the gateway, runtimes, and their effects. Physical networks, subnets, ports, quotas, and cgroup paths are resolved again on the target host. Old observations, grants, and allocations stay historical or unresolved until fenced. Environments stay stopped until an explicit new admission. Jobs are not blindly replayed. Missing durable data is not provisioned as an empty resource. Capacity and address-pool compatibility are revalidated.

## Failure handling

| Failure | Handling |
| --- | --- |
| Control-plane crash | Desired state and operation records survive. Reconciliation resumes on restart. Admission stays closed until invariants are rechecked. Absence of the control plane is not an instruction to run a job again. |
| Worker crash | A job already running may continue while the sidecar and workload path stay healthy. The sidecar reconnects, receives a new session epoch, and reconciles. An ambiguous launch stays unrepeated. A replacement broker fences the old authority. |
| Sidecar crash | Sidecar exit leaves the workload container running. The worker observes both components and reconciles or terminates the workload from that observation. Whether the sidecar is restarted in place or the environment is stopped is still an open liveness policy. |
| Workload crash | The worker inspects the workload container. The job outcome is taken from surviving evidence, or `LOST` after that evidence is exhausted. |
| Gateway crash | Workloads need not restart for that reason alone. The gateway restarts with a new session epoch, revalidates endpoints, and reacquires listeners. A stolen port is `PORT_CONFLICT`. |
| Host reboot | Live processes are gone. Runtime groupings, network attachments, routes, and incomplete operations are reconciled. Only explicitly durable project data is kept. An environment that should be running starts once for that boot. An interrupted job is resolved first and is not run again. A generation that might still be able to write or advertise stays potential until inspection shows otherwise. |
| Runtime API unavailable | Desired state is kept. Observed runtime state is `UNKNOWN`. Unknown mount, network, or route access blocks conflicting use and resource deletion. |
| Firewall drift or a missing guard | Affected admission closes. Routes are revoked. The surviving guard quarantines, or the affected runtimes are fenced if the guard cannot be established. |
| Route or VPN conflict | The affected network is degraded, new admission is denied, and it is quarantined when security is at risk. It is not silently renumbered. |
| Stale session or delayed result | The report is rejected using session epoch, attempt identity, and runtime generation. |
| Ambiguous Docker, systemd, filesystem, firewall, or gateway operation | Inspect identity and expected generation, then resume or block. Do not retry creation or deletion blindly, and do not substitute an empty resource. |

`STOPPED`, `CANCELED`, and `SUCCEEDED` are reported only with supporting observation. While recovery evidence is still being gathered, the attempt stays under investigation. Reconciliation status is not a job state. Terminal `LOST` requires the four conditions in ADR-0011: the execution is absent or its runtime is retired, that attempt cannot start later, no trustworthy terminal outcome remains, and every applicable evidence source has been inspected or is irrecoverable. A recovery deadline, a daemon restart, a missing heartbeat, a temporary communication failure, or a host reboot does not by itself establish `LOST`. The managed-job slot stays reserved until a terminal outcome is committed. A `LOST` job is not rerun. A healthy sidecar connection does not mean the workload container or the project process is healthy. Those conditions are observed separately.

## Shutdown

Environment stop persists desired state `STOPPED` and closes admission for new managed jobs. ADR-0002 then drains exposures before job cancellation. Emergency revocation denies traffic immediately. Planned retirement drains until the configured deadline. The lab fixture is 10 seconds, and it is not a platform default. Quarantine is applied when the policy requires it.

The active managed job is then canceled gracefully under ADR-0002 and ADR-0006. The workload container and the sidecar are stopped only after termination has been observed or the cancellation has been escalated to a forced stop. Termination intent is recorded before the external effect. Cancellation and timeout share that mechanism and store the reason separately. The first committed reason wins. The terminal outcome is the observed result: natural completion that races the request is `SUCCEEDED` or `FAILED` when the evidence supports it, `CANCELED` is recorded when cancellation caused the termination or prevented launch and that fact is verified, and `TIMED_OUT` is recorded when the timeout caused the termination and that fact is verified. A delivered signal or an exit code alone does not establish that cause. The three termination durations are daemon configuration recorded in ADR-0002. The lab supplies 10 seconds, 15 seconds, and 5 seconds as experimental values. They are not platform defaults. The durations and deadlines committed with a termination are resumed after a daemon restart. Admission stays closed while the termination is unverified. ADR-0011 records the state outcome and the desired-state priority. This exposure and fencing order is a proposed refinement of physical retirement. It is not an approved replacement of the ADR-0002 procedure.

Stop, recreate, and delete leave every `StorageResource` in place. Active storage bindings, network bindings, alias reservations, subnet allocations, and listener reservations can remain while the environment is stopped. Releasing a binding waits until the affected runtime is detached and that detachment is verified. A stopped container that could restart with the old writable mount or the old network attachment is not proof that the writer or the member is gone. Transient CPU, memory, PID, supervisor, and attachment commitments are released only after the relevant scope is verified gone. Ephemeral disk stays charged until its backend object is gone.

## Lifecycle vocabulary

Environment and job state names, and the transitions, journal states, idempotency scopes, `LOST` conditions, and database constraints recorded in ADR-0011, are the M2 contract. An unlisted state and event is rejected. The M3 name, configuration, and termination records in that ADR do not add a state. The three termination durations are daemon configuration, not accepted platform defaults. Subsystem names below come from ADR-0007 and ADR-0008. They do not extend the environment and job tables, and they do not mean the gates have been run.

Environment desired state: `RUNNING`, `STOPPED`, `DELETED`.

Environment observed state: `ABSENT`, `CREATING`, `STARTING`, `RUNNING`, `STOPPING`, `STOPPED`, `ERROR`, `UNKNOWN`.

Job state: `PENDING`, `STARTING`, `RUNNING`, `CANCELING`, `SUCCEEDED`, `FAILED`, `CANCELED`, `TIMED_OUT`, `LOST`.

`CANCELING` means a termination request is in progress and the terminal outcome is not yet established. The stored reason distinguishes user cancellation from timeout. During normal operation a terminal job result is written once. Reconciliation status is not a job state.

Storage records use the ADR-0007 vocabulary. A binding moves from `ACTIVE` to `REVOKING`, and to `REMOVED` only after `DETACHED_VERIFIED`. A resource is `READY` only after publication checks succeed. Deletion begins at `DELETE_REQUESTED` and retains a tombstone after the verified purge. `UNKNOWN` mount access and a recovery-required outcome block conflicting writers and deletion.

Network, attachment, subnet, service, exposure, allocation, and admission states use the ADR-0008 vocabulary summarized in the sections above. `READY` for a network requires verified policy. `UNKNOWN` attachments, advertisers, routes, and allocations block conflicting reuse. Recovery-required and blocked are explicit outcomes, not success.

## Storage ownership

ADR-0007 is the storage contract. The entities are:

| Entity | Meaning |
| --- | --- |
| `StorageResource` | Durable resource owned by exactly one project. The owning project and the resource identity are immutable. A deleted identity is not reused. |
| `StorageBinding` | An environment's accepted access to one resource: mount target plus `READ_ONLY` or `EXCLUSIVE_RW`. The binding is the reservation. |
| `MountInstance` | Observed or potential physical attachment for one runtime generation. It can be `UNKNOWN`. It is not the reservation. |
| `StorageBackend` | Trusted, opaque mapping from a resource to its physical object. The first adapter is a host-managed directory. A Docker named-volume adapter for suitable `DATA` resources is later. |
| `StorageOperation` | Durable lifecycle intent. It is written before Docker, filesystem, or Git side effects and kept for reconciliation. |

A binding's project, environment, and resource refer to the same project. That relationship is enforced with composite foreign keys and matching uniqueness constraints, not only by application checks. User-supplied host paths and Docker volume names are not authority.

The model includes `SOURCE_TREE`, `GIT_WORKTREE`, and `DATA`. V1 implements `SOURCE_TREE` and `DATA`. Platform-managed linked Git worktrees are deferred. An initial writable checkout is an independent standalone Git clone, or an ordinary imported directory, represented as `SOURCE_TREE`. The clone keeps its local `.git`, index, stash, uncommitted files, and local-only history. A clean status or a completed push is not evidence that unique source data can be recovered. Shared Git administrative directories, if linked worktrees are built later, stay with a trusted Git component and are not mounted into workloads.

Imported source is copied into platform-owned storage. The platform does not mount an arbitrary external host path chosen by a sidecar, launcher, or job.

## Access and consistency

For one resource the reserved set is any number of `READ_ONLY` bindings or exactly one `EXCLUSIVE_RW` binding. Mixed read-only and writable reservations are rejected. A second exclusive writer is rejected. The check runs inside a short serialized database transaction. A unique writable index by itself does not enforce that matrix.

Reservations last as long as the bindings do, including while the environment is stopped. A binding being removed moves to `REVOKING` first. `REVOKING` and unresolved bindings keep the reservation and block an incompatible replacement. The reservation is released only after every affected runtime and mount operation is resolved and physical access is `DETACHED_VERIFIED`.

An exclusive binding is exclusive among environments and among runtime generations. It does not serialize processes inside one environment. Terminals, services, and the single managed job can still race on files. Two potentially effective writable generations are forbidden even when they belong to the same environment and the same binding. A generation whose access is `UNKNOWN` counts as a potential writer.

Before a new writable runtime replaces an old one, the broker closes admission, stops workload processes, retires the old runtime, and shows that its effective and restartable access has ended. A job-leader exit, a Docker stop acknowledgment, an unlink, a lazy unmount, or a heartbeat timeout is not that proof. If the old access cannot be shown to have ended, the new conflicting writer is blocked.

A `READ_ONLY` mount is a live view of the resource as it changes. It is not an immutable snapshot. The platform does not offer application-level transactions, automatic rollback, or automatic repair of partial writes. Platform-managed payload changes follow the same reservation rules as workloads. Linux advisory locks do not replace the reservation or the mount.

Changing a binding's mode or mount target in V1 requires the affected runtime to be quiescent or recreated. Hot remount is not part of this direction.

```mermaid
sequenceDiagram
  participant Store as Metadata store
  participant Broker as Execution broker
  participant Old as Old writable runtime
  participant New as New runtime

  Store->>Store: Retain the exclusive reservation
  Broker->>Old: Close admission and stop workload processes
  Broker->>Old: Retire the runtime and block restart
  alt Access is still UNKNOWN or restartable
    Broker->>Store: Block the new conflicting writer
  else Detachment verified
    Store->>Store: Record DETACHED_VERIFIED, then release only a revoked reservation
    Broker->>New: Create the next generation from current bindings
  end
```

Recording `DETACHED_VERIFIED` allows a revoked binding to drop its reservation. An active binding keeps its reservation across a normal recreate. The new generation still needs its own committed mount intent and a post-create inspection. Network attachment and exposure route fencing follow their own records and do not release a storage reservation.

## Mount security

The broker is the only component that resolves a `StorageBackend` object, builds the mount plan, and creates the mounts. The plan is a deterministic specification bound to the current bindings and the runtime generation. The sidecar, the restricted launcher, and the workload do not receive the Docker socket, unrestricted mount or cgroup capabilities, host network or host PID namespaces, or arbitrary host-mount access.

Host layout is an internal implementation detail, not a client API. Resource payload is the only project data mounted into the workload. Wrapper directories, the platform identity marker, staging, quarantine, and operational directories stay outside that mount. Reserved destinations such as `/run/platform`, launcher control paths, and critical system paths are rejected. Workloads cannot modify protected storage ancestry.

Path checks use descriptor-relative constrained resolution, for example `openat2`, plus the expected backend-object identity. Docker resolves mount paths again on its own, so those checks do not remove the time-of-check/time-of-use gap. Protected ancestry and inspection after create are required. A privileged hostile host actor is outside the V1 threat model.

Bind mounts are explicit, private, and created with missing-source creation disabled. Unexpected nested mounts are refused. `READ_ONLY` must be physically read-only. `EXCLUSIVE_RW` must be physically writable and logically reserved. Recursive read-only behavior on the supported Docker and kernel versions is a validation gate, not a result already measured.

The proposed V1 deployment baseline is a rootful Docker daemon with `userns-remap`, non-root job identities, and a tracked project UID/GID. Ownership is set at provisioning or import. Start does not recursively change ownership of a live resource. The M5 identity gates for that baseline are recorded in `docs/qualification/m5-2026-12-03.md`. If a gate fails, the affected mechanism is reopened in ADR-0007. Rootless Docker and idmapped mounts are deferred. This baseline is not a claim that user-namespace isolation has been tested, and it is not a sandbox for deliberately hostile code.

```mermaid
sequenceDiagram
  participant Control as Control plane
  participant Store as Metadata store
  participant Broker as Execution broker
  participant Docker as Docker
  participant Launcher as Restricted launcher

  Control->>Store: Commit resource or binding intent and expected generations
  Broker->>Store: Read the current binding and runtime generation
  Broker->>Broker: Resolve the backend object and hash the mount plan
  Broker->>Docker: Create the labelled runtime
  alt Create acknowledgment lost
    Broker->>Docker: Rediscover by identity before any retry
  end
  Broker->>Docker: Inspect source identity, destination, mode, and generation
  alt Inspection fails or the mount is unauthorized
    Broker->>Store: Fail the runtime, refuse admission, and leave the resource in place
  else Inspection matches
    Broker->>Launcher: Admit jobs on the Attach session
  end
```

No managed job is admitted until mount inspection matches the committed intent and the network, firewall, and resource gates in ADR-0008 also match. An unauthorized mount fails that runtime and is kept out of admission. That failure does not move the `StorageResource` into the deletion quarantine and does not delete it. The phrase "failure/quarantine" in ADR-0007's mount-security paragraph is this runtime failure. The deletion quarantine later in this document applies only to an explicitly authorized resource deletion. That clarification is recorded for review on ADR-0007 and is not a rewrite of the storage contract.

## Lifecycle and recovery

The database is authoritative for desired ownership, reservations, and intent. It is not authoritative for physical state that has not been inspected. SQLite is the initial metadata database: WAL, `synchronous=FULL`, and foreign keys enforced on each connection. That configuration still depends on the filesystem and hardware honoring sync. The M2 record is `docs/qualification/m2-2026-11-30.md` and names a dirty worktree, so crash durability is not a closed test. A database transaction is not held open across Docker, Git, filesystem, systemd, firewall, or gateway I/O. Those effects cannot share one atomic commit with the database.

Every mutating storage step commits a `StorageOperation` first. The operation has a stable ID, an idempotency key, and a request fingerprint. The same key with different parameters fails. Mutating calls carry the expected resource, binding, and runtime generations. Network, exposure, firewall, and capacity mutations follow the same intent-before-effect rule in the shared journal.

Provisioning creates a private staging object, writes the payload and protected identity, flushes the required file and directory updates, and publishes with a same-filesystem rename that does not replace an existing object. The resource becomes `READY` only after the published identity is checked again. `rename` being atomic on one filesystem is not power-loss durability. A sync error means durability is not claimed. After a crash, reconciliation inspects the exact staging and final objects. It does not adopt an unrelated directory or create an empty stand-in.

On worker start, Docker recovery, and before a dangerous transition, incomplete operations are reconciled. An uncertain API result means inspect, compare identity and generation, then resume or block. Identity mismatch, an unverifiable old writer, or insufficient evidence fails closed in an explicit recovery-required state. That state blocks the unsafe follow-on operation. A heartbeat timeout is not physical fencing.

Environment deletion detaches that environment's mounts and then releases its bindings. It never deletes a `StorageResource`. Deleting a resource is a separate authorized operation. It is refused while any active or revoking binding, unresolved mount claim, conflicting operation, or potentially effective runtime access remains. Trusted storage code reopens the exact protected object, quarantines it with an identity-checked same-filesystem rename, and only then purges the quarantined object. Partial purge resumes without following untrusted symlinks or crossing unexpected mounts. A tombstone remains. Absence of the original path is not proof that deletion finished. Dirty or unpushed Git checkout data is kept unless the authorized deletion explicitly discards it. Network and listener reservations are released on their own verified paths. They are not a reason to delete the resource.

## Durability, backup, and restore

While the underlying storage stays healthy, project-owned resources survive normal environment stop, environment deletion, and runtime recreation. Disk corruption or destruction is not recoverable from Docker's own storage. Recovery from media loss requires a surviving independent backup. A copy on the same disk is not that backup.

V1 does not promise that every application write survives a process crash, forced cancellation, or power loss. Partial writes remain possible under ordinary Linux filesystem semantics. There is no general filesystem transaction and no application-consistent snapshot.

The V1 backup target is a manual quiesced export of the whole platform. Automated schedules, live online snapshots, replication, and incremental backup are deferred. The export path commits a maintenance barrier, fences writers, reconciles conflicting operations, copies the database through SQLite's Online Backup API, and copies the quiesced payloads, including standalone Git clone state. The manifest records format and schema versions, resource identities and generations, backend type, file metadata, ownership mapping, checksums, and verified completion. An export is marked `AVAILABLE` only after that verification. Destinations that are not trusted require encryption and authenticated metadata. Application-consistent contents still depend on the application being quiescent. ADR-0015 selects a directory format and an unencrypted first version for a trusted destination. It sets no recovery-time target.

Offline restore runs into a clean or fully fenced installation. Archive, manifest, SQLite integrity, foreign keys, resource inventory, and payload identity are verified before publication. A whole-platform restore keeps project, resource, and binding logical IDs, resolves physical paths again, and starts a new installation epoch. Old runtime instances, the gateway, and stale worker or sidecar credentials are rejected. Physical networks, subnets, ports, quotas, and cgroup paths are resolved again, and host capacity and address pools are requalified before any new admission. Environments stay stopped until a new runtime is explicitly admitted. A selective import into a live platform assigns new resource IDs. It does not silently overwrite live data. A separate replacement protocol would be required before an import could take the identity of an existing resource, and no such protocol is accepted. Creating a backup without a successful clean-install restore test does not demonstrate recoverability. Jobs are not blindly replayed, and missing durable data is not provisioned as an empty resource.

The Docker Attach gates passed on a clean commit in `docs/qualification/m9b-2026-12-29.md`. The first run is `docs/qualification/m1-2026-11-27.md` and names a dirty worktree. The M5 storage and `userns-remap` identity gates are recorded in `docs/qualification/m5-2026-12-03.md`. Crash durability of the metadata store is not a closed test. The M2 record is `docs/qualification/m2-2026-11-30.md` and names a dirty worktree. The M6 cgroup and admission gates are recorded in `docs/qualification/m6-2026-12-10.md`. The M7 network and firewall checks are recorded in `docs/qualification/m7-2026-12-12.md`. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The M9a guest checks are recorded in `docs/qualification/m9a-2026-12-24.md`. That run closes M9a. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`.

## Accepted direction and open decisions

**Accepted or proposed direction**

- One protected supervisor sidecar and one separate workload container per environment.
- Supervisor-initiated authenticated reverse gRPC to the assigned worker, on a platform-owned control network.
- Privileged runtime operations only through the worker/broker, with no unrestricted runtime socket on the sidecar, the launcher, the gateway, or the workload.
- A restricted workload-side launcher as PID 1, controlled by a broker-owned Docker Attach session. This is direction from ADR-0006. The M1 record is `docs/qualification/m1-2026-11-27.md` and names a dirty worktree. The clean rerun is `docs/qualification/m9b-2026-12-29.md`.
- Jobs as child records, with one managed-job slot per environment in V1. The slot includes a pending job and a job held for unresolved recovery. There is no job queue. The job inherits the environment envelope and does not take a second allocation.
- Environment and job lifecycle, crash recovery, the operation journal, idempotency scope, and the database constraints, as recorded in ADR-0011. The lab run is `docs/qualification/m2-2026-11-30.md`. That record names a dirty worktree, so M2 is not closed.
- Graceful cancellation of that job before the environment runtime grouping is stopped, with exposure draining and physical fencing from ADR-0008 around that procedure.
- Attempt identity, observed outcomes, crash recovery, and protection against blind duplicate execution.
- Workload processes confined to verified bindings of the same project's resources, without supervisor credentials or other environments.
- Project-owned `StorageResource` records, explicit `StorageBinding` reservations, observed `MountInstance` records, a backend-independent `StorageBackend`, and durable `StorageOperation` intent.
- Many `READ_ONLY` bindings or one `EXCLUSIVE_RW` binding, with reservations kept while environments are stopped, and no mixed or overlapping writers.
- Host-managed directories and restricted Docker bind mounts as the first backend. `SOURCE_TREE` and `DATA` first. Initial writable checkouts are standalone Git clones.
- Broker-only resolution of physical locations and creation of mounts, followed by inspection before job admission.
- Intent committed before external side effects, generation checks, and quarantine before irreversible resource purge.
- SQLite WAL with `synchronous=FULL` for lifecycle metadata, subject to the filesystem and hardware honoring sync.
- A manual quiesced backup and a verified offline restore, as recorded in ADR-0015. The M9a guest checks are recorded in `docs/qualification/m9a-2026-12-24.md`.
- Project-owned `NetworkResource` records, explicit `NetworkBinding` reservations, generation-scoped `NetworkInstance` and `NetworkAttachment` records, and hybrid subnet IPAM on Docker user-defined bridges. This is direction from ADR-0008 and is proposed for acceptance. The guest checks passed and are recorded in `docs/qualification/m7-2026-12-12.md`. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`.
- Docker embedded DNS with reserved aliases, explicit `ServiceDefinition` records, and generation-bound `ServiceEndpoint` observations. No custom DNS server.
- An independent unprivileged IPv4 loopback TCP gateway, dynamic listener reservations, broker-verified routes, and coordinated draining before endpoint reuse.
- Default-deny policy for managed paths, covering host input, output, and forward, plus the bridge, with Docker left in charge of its own NAT and filtering.
- Hybrid cgroups v2: systemd-managed parent slices, Docker-managed runtime limits, mandatory finite CPU, memory, and PID ceilings, and separate bounded infrastructure pools. `internal/systemd` opens the D-Bus connection with `github.com/coreos/go-systemd/v22/dbus`. `cmd/aicd` wires it. The journal and the broker do not.
- Single-host transactional admission with full memory and PID reservations, a configured static CPU-limit factor, weighted dominant-resource fairness, and PSI pressure gating, as recorded in ADR-0014. The gates passed and are recorded in `docs/qualification/m6-2026-12-10.md`.
- Go for orchestration and infrastructure programs, and Rust for `aic-launcher`. This is proposed in ADR-0009. M0 already used that selection.
- Launcher protocol v1: the frame layout, `HELLO`, `LAUNCH`, `INSPECT`, `CANCEL`, shutdown, session epochs, and error codes. The M3 log read is recorded in ADR-0010. `ReadLog` is field 15 of `proto/launcher/v1`. This protocol is proposed in ADR-0010. ADR-0006 gates 1 through 9 passed on the lab VM; the record is `docs/qualification/m1-2026-11-27.md`. The two gate 5 windows that need the execution journal passed in `docs/qualification/m9b-2026-12-29.md`.
- Environment names unique within a project until verified deletion, immutable environment IDs, and recreation that keeps the ID and allocates a new runtime generation. Desired runtime configuration on the environment and an immutable snapshot on each generation, including an explicit image reference, resolved image ID, and CPU, memory, and PID limits. Recorded in ADR-0011. Implemented in this tree. The M3 lab run is `docs/qualification/m3-2026-12-02.md`.
- The V1 sidecar is the control presence for one runtime generation. It holds that generation's certificate and a supervisor session whose epoch is separate from the launcher epoch. Job launch, cancel, inspect, and log read stay on the launcher. Start is complete when the workload is observed running. Sidecar exit leaves the workload running and does not restart the sidecar or stop the environment. Mutual TLS uses one host-issued certificate per generation. Recorded in ADR-0012. Implemented in this tree. The qualification run is `docs/qualification/m4-2026-12-02.md`.
- M5 storage states, detach, revoke, mount targets, host layout, import, and anonymous Git clone, as recorded in ADR-0013. M5a keeps the job uid and gid while remap is `none`. M5b's remap user and project id range are recorded in that addendum. The qualification run is `docs/qualification/m5-2026-12-03.md`.

**Open, and not part of a closed decision**

- Host-side log retention after the container is removed. Retrieval from a stopped container, while that container still exists, is ADR-0018. The live offset read is recorded in ADR-0010. `aicd` opens a fresh launcher connection for each operation and closes it when that operation ends, so launcher heartbeat timing and reconnect backoff do not apply. The sidecar session with `aicd` is a separate long-lived connection. Its redial interval is required daemon configuration.
- Per-job cgroups and any guarantee that every descendant process can be canceled.
- The execution journal's location and intent-before-effect order are ADR-0011. Crash durability of that store is not a passed test. Sidecar startup order and the liveness policy after sidecar failure are recorded in ADR-0012.
- Terminal session reconnect behavior: there is no reconnect. Disconnect ends the session.
- Docker Engine, bind-mount, firewall-backend, cgroup, and Attach compatibility on the supported host. The M5 `userns-remap` identity gates are recorded in `docs/qualification/m5-2026-12-03.md`. Failure of a critical gate reopens the affected mechanism. It does not silently drop the ownership, isolation, or admission invariants.
- The three ADR-0002 termination durations remain daemon configuration. The exposure drain is part of that shutdown order. Its deadline is required daemon configuration. The lab value of 10 seconds is not a platform default, and the integrated shutdown has not been run.
- Encryption for an untrusted backup destination, and recovery-time or recovery-point objectives. ADR-0015 records the export format.
- A selective restore protocol that would replace an existing resource identity. Selective import currently assigns new IDs.
- Multi-node worker failover, a second container runtime, and any claim of safe execution for deliberately hostile code.
- Numerical defaults that ADR-0014 did not close: subnet prefix length. The port pool and the exposure drain deadline are required daemon configuration. The lab fixture is ports 20000 through 29999 and 10 seconds. Those values are not compiled in. M6 pool sizes, `memory.low`, `cpu.weight`, and PSI thresholds are required configuration with no compiled value. The first CPU overcommit experiment is 1.0. Bypass and aging are deferred, not open scheduler choices.
- Stronger gateway identity than verified address grants when Docker reuses an address unexpectedly. If that guarantee is required and not demonstrated, the affected exposure is blocked or the contract is narrowed.
- A firewall backend other than the one in the M7 record. That run used iptables-nft plus platform nftables. `DOCKER-USER` alone and Docker's native nftables backend were not the backend under test. Host reboot, unplanned interface reuse, and the cgroupv2 probe match passed in `docs/qualification/m9b-2026-12-29.md`. Boot ordering across a Docker socket activation has no recorded check.
- VG-05 exposure routing. The guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The stronger FR-84 no-misdelivery claim is not accepted.
- Optional I/O limits, a non-zero workload swap allowance, and bandwidth shaping stay unqualified.
- The M2 lifecycle, journal, idempotency, fingerprint, and schema contract is ADR-0011. The lab run is `docs/qualification/m2-2026-11-30.md`. That record names a dirty worktree, so M2 is not closed.

**Deferred**

- Platform-managed `GIT_WORKTREE` checkouts and protected shared Git metadata.
- A Docker named-volume adapter for suitable `DATA` resources.
- Shared writable mounts across environments.
- Rootless Docker, idmapped mounts, automatic snapshots, and scheduled or incremental backup.
- Per-job cgroups, public exposure, custom DNS, DNS SRV, replica routing, and a service mesh.
- Multiple workload networks, host networking, macvlan, overlay, IPv6 managed networking, static endpoint addresses, and in-place subnet resize.
- UDP and QUIC exposure, native tunnels, and authenticated HTTP previews.
- Domain allowlists, TLS inspection, and application-content filtering.
- Strict per-workload connection-tracking isolation, per-project network QoS, and eBPF bandwidth control.
- Distributed scheduling, automatic preemption, and ordinary eviction of durable project data.

## Related records

- [ADR-0001](docs/adr/0001-environments-and-jobs.md) — environment and job entity model.
- [ADR-0002](docs/adr/0002-graceful-environment-shutdown.md) — proposed shutdown procedure. The three termination durations are daemon configuration. The lab values are not platform defaults.
- [ADR-0003](docs/adr/0003-job-execution-and-process-supervision.md) — attempt identity, cancellation evidence, and recovery rules. The in-container placement in that ADR is superseded.
- [ADR-0004](docs/adr/0004-supervisor-communication.md) — reverse gRPC sessions, fencing, and reconnection. ADR-0008 places that stream on the control network.
- [ADR-0005](docs/adr/0005-protected-sidecar-supervision.md) — sidecar placement, broker privilege, and independent component failure.
- [ADR-0006](docs/adr/0006-secure-job-launching-and-process-control.md) — restricted launcher and Docker Attach. The M1 record is `docs/qualification/m1-2026-11-27.md` and names a dirty worktree. The clean rerun is `docs/qualification/m9b-2026-12-29.md`.
- [ADR-0007](docs/adr/0007-storage-persistence-and-consistency.md) — storage ownership, bindings, mount security, and durability limits. The M5 storage gates are recorded in `docs/qualification/m5-2026-12-03.md`. The M9a restore gates are recorded in `docs/qualification/m9a-2026-12-24.md`.
- [ADR-0008](docs/adr/0008-networking-service-exposure-and-resource-management.md) — networks, exposure, firewall, cgroups, and admission. Proposed for acceptance. Section 17 records the 2026-12-10 direction. Section 18 records the 2026-12-11 decisions. The M7 guest checks are `docs/qualification/m7-2026-12-12.md`. The M8 guest checks are `docs/qualification/m8-2026-12-24.md`. That run closes M8. The VG-06 drift limits are recorded in section 18.6. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`. VG-07 through VG-14 are the M6 record.
- [ADR-0009](docs/adr/0009-implementation-languages.md) — Go for orchestration and Rust for `aic-launcher`. Proposed.
- [ADR-0010](docs/adr/0010-launcher-protocol-v1.md) — launcher protocol v1. Proposed. The two gate 5 windows that need the execution journal passed in `docs/qualification/m9b-2026-12-29.md`.
- [ADR-0011](docs/adr/0011-lifecycle-journal-and-crash-recovery.md) — environment and job lifecycle, admission, crash recovery, the operation journal, idempotency, and database constraints. Accepted for the paths it records. The lab run is `docs/qualification/m2-2026-11-30.md`. That record names a dirty worktree, so M2 is not closed.
- [ADR-0012](docs/adr/0012-sidecar-control-presence.md) — sidecar control presence, certificate issuance, and supervisor session epoch. Accepted for the M4 decisions it records.
- [ADR-0013](docs/adr/0013-project-storage.md) — M5 storage states, mounts, import, clone, and the M5b user-namespace addendum. Accepted for the choices it records. The qualification run is `docs/qualification/m5-2026-12-03.md`.
- [ADR-0014](docs/adr/0014-resource-enforcement-and-scheduling.md) — M6 resource enforcement, the capacity ledger, weighted dominant-resource fairness, PSI admission, and XFS project quotas. Accepted for the decisions it records. The qualification run is `docs/qualification/m6-2026-12-10.md`.
- [ADR-0015](docs/adr/0015-backup-and-restore.md) — whole-platform export and offline restore. Accepted for the decisions it records. The M9a qualification run is `docs/qualification/m9a-2026-12-24.md`.
- [ADR-0016](docs/adr/0016-interactive-terminals.md) — interactive terminal sessions. Accepted 2026-12-29. The qualification run is `docs/qualification/features-2026-12-29.md`.
- [ADR-0017](docs/adr/0017-sidecar-certificate-renewal.md) — in-place sidecar certificate renewal. Accepted 2026-12-29. The qualification run is `docs/qualification/features-2026-12-29.md`.
- [ADR-0018](docs/adr/0018-logs-from-stopped-containers.md) — job log reads from a stopped container. Accepted 2026-12-29. The qualification run is `docs/qualification/features-2026-12-29.md`.
- [ADR-0019](docs/adr/0019-install-and-upgrade.md) — production install, upgrade, and restore-based rollback. Accepted 2026-12-29. The qualification run is `docs/qualification/features-2026-12-29.md`.
