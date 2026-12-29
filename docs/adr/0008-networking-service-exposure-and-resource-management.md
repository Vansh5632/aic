# ADR-0008 — Networking, Service Exposure, and Resource Management

- **Status:** Proposed for acceptance as V1 architectural direction for networking, exposure, and firewall. Resource hierarchy, capacity accounting, scheduling, and pressure admission are superseded where ADR-0014 says so. Section 17 records the 2026-12-10 M7 direction. Section 18 records the 2026-12-11 decisions and supersedes the sentences it names. The clean lab run is `docs/qualification/m7-2026-12-12.md` at commit `90c6116203a2a5d6079a4f72145375a8f2d53a95`. That run accepts the guest checks it lists. It does not accept VG-05, the VG-06 drift measurement, host reboot, or unplanned interface reuse. Section 18.6 records the drift limits, the lab port pool, the lab drain deadline, and the probe level. Those measurements have not been run. Section 19 records the 2026-12-20 M8 implementation choices. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The stronger FR-84 no-misdelivery claim is not accepted. Gate A, Gate A2, and `docs/qualification/m7-2026-12-11.md` do not accept the gates. VG-07 through VG-14 stay the M6 record.
- **Date:** 2026-11-26
- **Scope:** Single-host Linux/Docker; Phase 1.5.1–1.5.7.
- **Related:** [ADR-0001](0001-environments-and-jobs.md), [ADR-0002](0002-graceful-environment-shutdown.md), [ADR-0003](0003-job-execution-and-process-supervision.md), [ADR-0004](0004-supervisor-communication.md), [ADR-0005](0005-protected-sidecar-supervision.md), [ADR-0006](0006-secure-job-launching-and-process-control.md), [ADR-0007](0007-storage-persistence-and-consistency.md).
- **Design basis:** Phase 1.5 discussions. Project-owned network resources with explicit bindings were explicitly selected in Phase 1.5.1. This ADR consolidates that decision and the subsequent recommended contracts for adoption; it is not evidence of implementation or successful tests. Numerical defaults and backend compatibility are hypotheses until qualified.

## 1. Context and design goals

The platform is an open-source engineering project for persistent development and execution environments, not a distributed hosting product. A project may own multiple long-lived logical environments; physical workload runtimes are replaceable. Each running environment has a protected supervisor sidecar using authenticated reverse gRPC, a restricted workload-side launcher controlled through broker-owned Docker Attach, and at most one active managed job. Unmanaged services and terminals may coexist. Jobs inherit their environment's resource and network envelope.

ADR-0007 separates project-owned durable data from compute and requires physical writer fencing before conflicting access. Networking and execution capacity must preserve the same separation between durable authorization, runtime realization and observed evidence. A database update cannot atomically change Docker, Linux packet filtering, listening sockets, cgroups or filesystems. Durable operation intent, identity-bound effects and conservative reconciliation are therefore core design requirements.

Goals: intentional peer connectivity, isolated control traffic, stable internal names, dynamic private service access, enforceable workload budgets, protected cancellation/recovery capacity, and predictable admission under failure. Optimize for correctness, explainability and experimentally verified limits rather than maximum utilization or zero-downtime replacement.

## 2. Decision summary

| Phase | V1 architectural baseline |
| --- | --- |
| 1.5.1 | Project-owned logical networks; explicit same-project environment bindings; separate protected control network. |
| 1.5.2 | Docker user-defined bridge backend; platform allocates subnets, Docker allocates endpoint IPs; independent network, binding and runtime generations. |
| 1.5.3 | Docker embedded DNS and reserved network-scoped aliases; lightweight SQLite service catalog; explicit service declarations, not a custom DNS server. |
| 1.5.4 | Independent unprivileged host-side TCP exposure gateway; IPv4 loopback listeners; existing SSH forwarding for remote owner access; HTTP proxy extension later. |
| 1.5.5 | Default-deny restrictions for managed network paths; Docker keeps its own NAT/filtering; platform-owned Netfilter guard, including host-local, bridge and gateway paths. |
| 1.5.6 | Unified cgroups v2; systemd-managed parent slices and Docker-managed runtime cgroups; mandatory CPU, memory and PID ceilings; separate bounded protected infrastructure. |
| 1.5.7 | Superseded for scheduling and overcommit by ADR-0014. The surviving contract is single-host transactional admission, full memory, swap, and PID reservations, a configured static CPU-limit factor, a persistent ledger, and pressure gating. The scheduler is weighted dominant-resource fairness with strict per-project FIFO. Round-robin, bypass, and aging are not the V1 policy. |

Architectural contracts take precedence over implementation convenience. A required control that cannot be enforced on a deployment blocks admission. Optional capabilities must be reported as unsupported, not silently claimed as enforced. Reopen the affected decision if qualification disproves its mechanism.

## 3. Component and authority boundaries

```mermaid
flowchart TD
    CP[Control plane and SQLite] --> AC[Admission and capacity controller]
    CP --> B[Trusted host execution broker]
    AC --> B
    B --> D[Docker and systemd]
    B --> F[Privileged firewall installer]
    B --> S[Storage and quota backend]
    SC[Protected supervisor sidecar] -->|Authenticated reverse gRPC| B
    B -->|Private Docker Attach control| L[Restricted workload launcher]
    B -->|Verified route grant| G[Unprivileged exposure gateway]
    U[Owner client or SSH tunnel] --> G
    G -->|Authorized TCP forwarding| W[Workload services]
    L --> W
    D --> W
    F -.-> G
    F -.-> W
```

- Control plane authorizes project operations, schedules work and owns desired state and durable records. Network, storage, resource and admission controllers may be internal modules, not separate distributed services.
- The trusted broker is the only platform authority for privileged Docker operations; systemd and the narrow firewall/quota helpers operate under its trusted authority boundary. No arbitrary privileged command API is exposed to workloads or sidecars.
- Sidecars have authenticated control sessions, separate network membership and independent budgets. They do not receive Docker credentials, unrestricted host cgroup access or project storage by default. The launcher has no management TCP listener.
- The gateway handles arbitrary application bytes in a separate unprivileged host process. It has a dedicated identity, bounded resources and an authenticated control interface; no Docker socket, supervisor secrets, arbitrary host-path access or unrestricted upstream selection.
- Workloads receive only authorized storage, networking, process privileges and resource ceilings. Application-level authentication and consistency remain application responsibilities.

## 4. Network resource model and ownership (1.5.1–1.5.2)

| Entity | Authoritative meaning and lifetime |
| --- | --- |
| `NetworkResource` | Stable project-owned logical network; immutable owner, kind, connectivity profile, backend, desired specification generation and lifecycle status. |
| `NetworkBinding` | Same-project environment membership authorization with its own generation and reservation state; persists across ordinary stop/recreate. |
| `NetworkInstance` | Physical realization; network specification generation, instance generation, Docker network ID, daemon/installation identity, subnet/gateway, specification hash and observed state. |
| `NetworkAttachment` | Observed or potentially effective endpoint; binding, network instance and runtime IDs/generations; Docker endpoint ID, IP/MAC, host interface evidence and verification time. |
| `NetworkBackend` | Typed provision/inspect/prepare attachment/remove/list interface; initial adapter is Docker user-defined bridge. |
| `SubnetAllocation` | Host-scoped durable CIDR reservation, normalized range, owner network instance, operation identity and release state. |
| `NetworkOperation` | Typed durable operation in the shared lifecycle journal, not a second independent transaction system. |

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

- `PRIVATE`: at most one non-removed environment binding. `SHARED`: multiple explicitly authorized same-project bindings. Default connected environment gets a private project-owned network; shared networks require intentional configuration.
- V1 permits one reserved workload binding per connected environment (exactly one for a ready connected runtime). `OFFLINE` uses explicit Docker `none` with no workload attachment. Revoking/unknown bindings continue to occupy their reservations.
- Connectivity profile belongs to the logical network (`INTERNAL` or `INTERNET_ENABLED`); offline is an environment mode. Mixing egress profiles inside one bridge is not supported because members can relay traffic. Multiple workload network bindings are deferred.
- Network membership allows peer connectivity, not fine-grained service/port authorization. Same-network peers are not authenticated merely by membership. Separate bridges are not a complete security boundary without host policy enforcement.
- Control network is platform-owned, not an attachable project resource. Workloads never join it; supervisors never join workload networks. Prohibit host networking, arbitrary drivers, uncontrolled network attachment, automatic Docker port publishing and arbitrary driver options.
- Physical names/labels/IPs are discovery metadata only. Broker resolves actual physical identity; IDs and generations are not credentials. The logical network survives safe physical recreation; IPs do not form stable service identities.

### 4.1 IPAM and host conflicts

Use administrator-configured IPv4 address pools. The platform allocates non-overlapping subnets to network instances; Docker assigns dynamic endpoint IPs. Fixed-size `/26` allocations are an illustrative default, not a mandatory prefix or host-scale promise. Static endpoint addresses, IPv6 networking, subnet resizing in place and multi-host drivers are deferred.

Before allocation, normalize ranges; inspect platform reservations, Docker IPAM, relevant host addresses/routes, LAN/VPN networks and control-network ranges. Exclude conflicting ranges (not the generic default route itself). Serialize reservation in SQLite, revalidate before Docker creation and verify physical allocation after creation. Unique CIDR text is insufficient; reject any overlapping interval. Track address, bridge and endpoint-slot capacity separately; theoretical address space is not operational capacity.

`SubnetAllocation`: `RESERVED -> ALLOCATED -> RELEASING -> RELEASED`; ambiguous effects become `BLOCKED` and remain occupied. Release only after physical retirement, endpoint and route cleanup, firewall/conntrack reconciliation and resolution of conflicting outstanding operations. A VPN or new host route can introduce conflicts later; monitor route changes, degrade affected networks, deny new admission and quarantine where security is at risk. Never silently renumber a running network.

### 4.2 Provisioning, attachment and deletion

- Network state: `ALLOCATING -> PROVISIONING -> READY`; ambiguous outcomes `RECOVERY_REQUIRED`; drift `DEGRADED`; explicit deletion `DELETE_REQUESTED -> DELETING -> DELETED` only after dependency cleanup. `READY` requires logical validity, physical identity/configuration and verified policy.
- Persist stable operation and physical-instance identity, subnet reservation and specification hash before Docker create. Configure bridge name, subnet/gateway, internal flag and IPv4-only baseline using broker-approved values. Inspect actual driver/options, labels, daemon identity, subnet and guard before accepting. A lost create response is reconciled by inspecting exact candidate identity and configuration; duplicate or mismatched candidates block, not blindly create/adopt.
- Commit attachment intent carrying current binding, physical-network and runtime generations before container creation. Configure membership at create, never start arbitrary code on a default network and attach later. A bootstrap guard denies unknown endpoints even during initial launcher startup. Inspect effective membership, IP/MAC and host endpoint, install verified policy, then open workload admission.
- Attachment state: `PREPARING -> CREATING_RUNTIME -> VERIFYING -> ATTACHED -> DETACHING -> DETACHED_VERIFIED`; `UNKNOWN` blocks conflicting reuse. Binding revocation increments generation, rejects new effects and retains reservation until old runtime, established access and outstanding actions are fenced.
- Network binding/profile changes require controlled runtime or network replacement in V1; immediate restrictive quarantine precedes slow cleanup. No arbitrary live attach/detach. A stopped container that could restart with old access must be retired or permanently fenced before releasing membership. Section 17 narrows the §7.4 sentence that allows a live restrictive profile change: `INTERNET_ENABLED` to `INTERNAL` is live only after a qualification proves that existing connections and DNS forwarding are revoked. Until that proof exists, the behavior is quarantine and recreation.
- Deletion first rejects new bindings; require no retained bindings, potential attachments or conflicting operations. Revoke gateway routes, verify physical network identity, remove it, verify absence and policy cleanup, then release subnet. Missing network may be recreated only after old realization is fenced, with a new instance generation and endpoint/route invalidation. Unlike missing durable storage, a missing bridge is not itself loss of user data.

## 5. Internal service discovery (1.5.3)

Choose Docker embedded DNS (normally `127.0.0.11` on user-defined networks) with broker-managed aliases and SQLite metadata. No external registry server, custom DNS server, DNS SRV scheme, replica routing or load balancer in the initial design.

| Entity | Contract |
| --- | --- |
| `NetworkAliasReservation` | Primary stable DNS label tied to logical network binding; reserved while stopped or revoking; unique within logical network. |
| `ServiceDefinition` | Optional explicit declaration owned by an environment/project: stable service ID/name, port, transport/application protocol, optional health config and generation. |
| `ServiceEndpoint` | Observation tied to definition, verified attachment, current binding/network/runtime generations, IP/port and health evidence/timestamp. |

One primary alias per connected environment supports multiple declared services by port, e.g. `backend:8080` and `backend:9090`. Declaration does not launch a process, open a firewall rule, grant peer access or publish a host port. Arbitrary listening sockets are not automatically exposed.

Names: conservative lowercase DNS label, 1–63 characters, starting with a letter, ending alphanumeric; reserve infrastructure names/prefixes (`localhost`, `host`, `gateway`, `docker`, `platform-*`, `broker`, `control-plane`, `supervisor`). Check normalized alias uniqueness including revoking reservations and automatically registered Docker names/hostnames/short IDs; inspect DNS names where supported. Display names are separate. Aliases remain reserved across stop/recreate; rename/release is explicit and fenced. Prefer not to automatically reassign old aliases to unrelated environments.

### 5.1 Reachability and readiness

Keep runtime state, endpoint verification, reachability and application readiness separate. Service status may be `UNBOUND`, `STOPPED`, `STARTING`, `REACHABLE`, `READY`, `UNHEALTHY` or `UNKNOWN`. DNS existence or a running container does not prove an application listens. TCP probe establishes observed reachability from a defined observer; only a configured successful readiness check establishes `READY`. Expire observations; never use stale health evidence as authorization.

TCP and optional HTTP probes are supported targets for V1; restrict probes to broker-verified endpoints, with bounded time/response size and no arbitrary redirects or host destinations. Use restricted probe identity and egress. Disable inherited image health checks unless their credentials, timing and admission behavior are qualified. Health does not control Docker DNS publication.

### 5.2 Replacement and caching

Break before make: invalidate old service endpoints and exposure routes, retire old runtime, verify old network advertisement absent and resolve outstanding operations, retain logical alias reservation, then attach and verify new runtime. Unknown old advertisers block replacement. Stable alias does not imply seamless connections or zero downtime.

Clients must re-resolve names and reconnect; DNS caches and pools can retain stale addresses. A reassigned IP may reach a different peer within the authorized communication domain. Application authentication (e.g. verified TLS identity) is required where identity matters. The platform cannot promise that arbitrary client caches never misdeliver. Trusted gateway routing has a stricter coordinated fencing contract below; it must not use arbitrary DNS as identity.

## 6. Port forwarding and service exposure (1.5.4)

Choose a dynamic host-side TCP gateway instead of Docker port publishing as the primary mechanism. Exposure lifecycle is independent of container creation. The gateway forwards bidirectional streams with bounded buffers, connect/idle deadlines, correct half-close behavior, connection accounting and cancellation. Supports raw TCP, HTTP/HTTPS passthrough, WebSocket, database protocols and gRPC over TCP. UDP and QUIC are deferred.

| Entity | Contract |
| --- | --- |
| `ServiceExposure` | Project-scoped authorized service reference, mode, scope, desired state and generation. |
| `ListenerReservation` | Host-wide transport/bind-address/port reservation, independent of runtime lifetime. |
| `ExposureRoute` | Current verified service endpoint, service/exposure/binding/network/runtime generations, route generation, destination and gateway session epoch. |
| `GatewayDestinationGrant` | Broker-authorized kernel-side destination permission for current endpoint, port, interface and route; never user-selected raw destination. |

V1 mode: `TCP_FORWARD`, `LOCAL_ONLY` on IPv4 `127.0.0.1`; remote owner access through existing SSH local forwarding to that listener. The port pool is required daemon configuration. A missing pool refuses exposure configuration. Explicit approved ports remain allowed. The lab fixture is 20000–29999. That range is not compiled in, and it is not a platform default. Public bind, IPv6 listeners, native tunnels and authenticated HTTP previews are deferred. Loopback is not authentication: local accounts and malicious browser content may access it; application authentication remains necessary where applicable. SSH access and destination permissions must be administered separately; do not treat arbitrary SSH users as project-authorized automatically.

Reserve listener in a short DB transaction, bind and retain the actual socket (no check-then-close race), verify address, activate current route and record observed state. Do not use socket-sharing settings that permit another listener to steal traffic. Kernel bind is final authority; on initial automatic allocation a conflict may select another port, but a published port remains stable until explicit change/deletion. Gateway crash may allow a host process to claim the port; report `PORT_CONFLICT`, not silent reassignment. Coordinate with host ephemeral allocation if appropriate.

Exposure desired states `ENABLED`, `DISABLED`, `DELETE_REQUESTED`; observed states include `PROVISIONING`, `LISTENING`, `ACTIVE`, `UNAVAILABLE`, `DRAINING`, `CLOSING`, `CLOSED`, `RECOVERY_REQUIRED`. A stopped service may keep its listener reservation; no valid route means promptly close raw TCP or, for a future HTTP mode, return 503. Never fall back to another endpoint. Disabled exposures may retain reservation by policy. Deletion releases port only after listener/connection cleanup, independent of service/environment deletion.

### 6.1 Generation-safe forwarding and route retirement

The gateway gets a broker-verified route grant, not an arbitrary IP/port or hostname from clients. Route validity includes installation epoch, gateway session, exposure/service/binding/network/runtime generations and current verified endpoint. Restrict the kernel OUTPUT path to the gateway identity and current destination set. Authenticate control messages, reject stale epochs, use idempotent operations and bounded renewable grants.

A generation check immediately before dialing does not eliminate address-reuse TOCTOU. For coordinated retirement:

1. Commit retirement intent; close new route installation and acquisition for the old runtime.
2. Synchronize route acquisition/revocation; cancel or resolve in-flight dials and route-install operations.
3. For planned retirement, drain existing sessions until the configured drain deadline. The deadline is required daemon configuration. The lab fixture is 10 seconds. It is not compiled in, and it is not a platform default. For emergency or security revocation, deny traffic and force-close immediately.
4. Close all remaining forwarded sockets and verify no usable route references remain; remove destination grants and reconcile dependent policy/flow state.
5. Only then retire the old endpoint and permit conflicting address reuse; integrate with ADR-0007 writer fencing. Create replacement and activate new verified route on the same reserved listener.

If gateway revocation is uncertain, physically terminate/fence the gateway and verify its connections are gone (no inherited/transferred descriptors) before reuse. Grant expiry limits stale authority but is not proof of physical fencing. Broker loss triggers expiry and bounded connection cleanup; gateway restart uses a new session epoch, revalidates endpoints and reacquires listeners, not a stale saved route table. Workloads need not restart just because the gateway crashed.

**Residual risk / release gate:** Docker-managed dynamic IPs can be released/reassigned unexpectedly before observation. IP/port grants alone cannot authenticate a runtime; periodic reconciliation and short leases reduce but do not eliminate this race. Investigate binding upstream authorization to verified endpoint-interface identity and lifetime, or authenticated upstream transport. Qualify actual packet paths and unexpected-reuse behavior. If strong no-misdelivery is required but not demonstrated, block the affected exposure configuration or explicitly narrow the contract; do not claim unconditional identity-safe routing. Managed retirement safety is mandatory.

### 6.2 Future HTTP extension

Keep the same exposure authorization and route lifecycle, use established HTTP/reverse-proxy libraries (not a custom HTTP parser). Prefer hostname-based previews on a separate registrable domain from management UI, explicit hostname routes, scoped authentication, TLS, sanitized forwarding headers, no management cookies/credentials to workloads, CSRF and WebSocket origin checks, and reject arbitrary CONNECT/unsupported upgrades. Track keep-alive requests, upstream pools and upgraded connections during drain. Public exposure requires separate threat review and operational controls.

## 7. Outbound security and firewall enforcement (1.5.5)

Netfilter is the enforcement substrate. Docker remains responsible for bridge mechanics, NAT and its own filtering. Our platform adds restrictive controls; it does not flush or replace Docker/host-owned rules. Qualify the established Docker iptables backend using iptables-nft alongside independent platform nftables tables and a minimal bridge-family guard. Pin kernel, Docker, firewall tools and supported host configuration; native Docker nftables or an iptables-only integration with `DOCKER-USER` can be separately qualified alternatives. Do not mix conflicting managers or assume every host distribution works. Initially test in a dedicated Linux VM.

### 7.1 Connectivity contract

| Path | OFFLINE | INTERNAL | INTERNET_ENABLED |
| --- | --- | --- | --- |
| Own loopback | Allow | Allow | Allow |
| Authorized peers on same network | No | Allow | Allow |
| Internal service DNS | No | Allow | Allow |
| External DNS forwarding | Deny | Deny | Approved upstream path |
| Workload-initiated public internet | Deny | Deny | Policy-controlled |
| Host management, other managed networks, private LAN/VPN | Deny | Deny | Deny by default |
| Explicit gateway-originated exposure and replies | Deny | Allow | Allow |
| Unsolicited routed ingress | Deny | Deny | Deny |

`INTERNAL` uses Docker's internal network setting plus platform restrictions. It is not absolute information-flow isolation when explicit inbound exposure or peer relaying exists. `INTERNET_ENABLED` is the practical connected development profile, not unrestricted host access. The historical proposal in this paragraph allowed optional explicit TCP 22. Section 17 replaces that hypothesis for M7: the initial `INTERNET_ENABLED` egress is public IPv4 TCP 80 and 443, an approved DNS path, and bounded ICMP whose exact types are still unqualified. TCP 22, TCP 25, and UDP 443 are denied. Other ports and QUIC stay denied unless a later authorization says otherwise. These remain tunable hypotheses, not a package-compatibility guarantee. Same-bridge peer traffic is not limited to the external port list.

### 7.2 Packet paths and policy ordering

| Path | Required enforcement |
| --- | --- |
| Host `INPUT` | Deny workload-initiated host services including bridge gateway, management and exposure control listeners. Permit only explicitly authorized replies/control traffic. |
| Host `FORWARD` | Enforce profile, ingress/egress interfaces, destination classification, cross-network denial, and unsolicited ingress denial; retain Docker's restrictions. |
| Host `OUTPUT` | Restrict gateway and health-probe process identities to current grants and explicitly needed control/reply traffic. Separate gateway client-facing replies from upstream initiation. |
| Layer-2 bridge | Deny unknown endpoint membership, unsupported IPv6 and unauthorized peer paths (including sidecar-to-sidecar); allow required IPv4/ARP; validate source IP/MAC where supported. |
| Docker/host-mediated DNS | Enforce forwarding policy even when queries are emitted by infrastructure rather than directly by a workload. |

Use verified ingress/egress topology, endpoint identity, address/port and direction, not source address alone. Classify post-NAT and original destinations where translation matters; do not assume published host ports are harmless. Managed workloads do not publish Docker ports. Keep hard deny/quarantine before any permissive stateful rule. Reject invalid/untracked traffic except explicitly justified cases; allow only authorized established/reply flows and narrowly needed related traffic; do not enable unnecessary conntrack helpers.

Protected host sets include private, loopback, link-local, shared and relevant non-global special-purpose IPv4 ranges, all managed/control subnets, host addresses, LAN/VPN routes and administrator-protected destinations. Allow same-network peers and authorized gateway replies only through their specific rules before general destination denial. Publicly numbered private infrastructure can exist: classify routes/uplinks too, not just RFC1918. Projects cannot remove host protection. No domain-allowlist, TLS inspection or application-content control promised; DNS answers do not authenticate later traffic and HTTPS can carry DoH or other protocols.

### 7.3 DNS, IPv6, capabilities and control network

- Pin a patched Docker version; test embedded DNS on exclusively internal networks with host-local and remote resolvers, search suffixes, unknown names, UDP/TCP DNS and actual external observation. No external query may leave via an internal profile, including via a daemon-host forwarding path. CVE-2024-29018 illustrates why this is a required gate. If it fails, block the profile or explicitly qualify an internal-only resolver / no-DNS variant rather than weakening isolation.
- For internet-enabled networks use approved upstream resolver configuration; reject arbitrary host-gateway mappings or runtime resolver options that weaken policy. Direct external DNS is restricted; DoH over permitted HTTPS is not generally prevented. Verify DNS policy through actual packet/proxy paths, not only response codes.
- IPv4-first is not enough: disable IPv6 allocation, constrain namespace interfaces, deny unsupported IPv6 at host and bridge paths (including link-local), and bind gateway to IPv4 loopback only. Do not globally disable unrelated host IPv6.
- Remove workload `CAP_NET_ADMIN`, `CAP_NET_RAW` and unnecessary privileges including `CAP_SYS_ADMIN`; prohibit privileged/host networking, arbitrary namespace and sysctl changes, Docker socket and exposed host network devices. Use non-root job identities, `no-new-privileges`, seccomp and supported LSM/userns-remap policy. These controls do not eliminate application relays over allowed TCP.
- Control network: allow sidecar-initiated authenticated reverse gRPC to the broker's dedicated endpoint and its replies; deny other host services, internet, workload networks and sidecar-to-sidecar traffic. Preserve session/generation fencing from ADR-0004/0005. Broker listener is scoped to intended control path. No workload control listener.

### 7.4 Policy model and application lifecycle

`NetworkPolicy` defines authorized profile, allowed protocol/ports, DNS/exposure policy and generation. Host-wide protected destination/uplink rules are separately administered. `PolicyInstance` records physical network generation, host boot ID, compiler/backend version, desired specification hash, observed policy hash, state and verification time. `GatewayDestinationGrant` is tied to current exposure and verified attachment; concurrent identical destination permissions must remain correctly accounted for when one route is revoked.

Use a deterministic compiler over a consistent desired-state snapshot, normalized specifications, validated inputs and atomic platform-owned updates where supported. Serialize conflicting apply operations and reject stale snapshots. A narrow privileged backend applies/inspects/quarantines/removes managed objects; do not expose a generic firewall shell command API. Verify effective hook placement, identities, routes, Docker coexistence and packet behavior as well as ruleset hashes.

Install a bootstrap deny guard before managed Docker runtimes can start or restore. Reserved bridge naming aids classification but is not identity; unknown managed bridge/endpoint traffic must be denied. During startup allow only the trusted launcher until endpoint membership and required policies are verified. Test both Layer-3 and Layer-2 paths. Prefer no autonomous container restart or Docker live-restore in the qualified V1 profile. Do not equate daemon absence with runtime absence.

Live updates: destination grants, emergency quarantine and restrictive host policy changes. Material profile changes use generation-fenced replacement; tightening takes effect before lengthy recreation. Section 17 is the M7 rule for a profile change: live `INTERNET_ENABLED` to `INTERNAL` waits on proof that existing connections and DNS forwarding are revoked, and the unproven case is quarantine plus recreation. Quarantine must override established conntrack flows. Resolve stale flow state before address/subnet reuse; targeted cleanup requires validated tuple/zone identification, never indiscriminate host-wide conntrack flushing. Gateway route admission begins only after kernel grant installation; revoke/drain route and remove grant before reuse (emergency denial first).

On boot, daemon restart, route change, observed policy drift or stale observation: close affected admission, revoke routes, quarantine under surviving guard, reconcile actual network and rule state, and resume only after verification. If guard cannot be established, terminate/fence affected runtime(s) through trusted external authority. A failed atomic policy update must retain the previous safe state or quarantine. Arbitrary privileged external firewall removal can create a gap before detection; no claim of continuous protection against hostile host administration. Measure drift detection and containment separately from controlled-transition safety.

## 8. Resource enforcement and protected infrastructure (1.5.6)

Use unified cgroups v2 on a qualified systemd/Linux deployment with rootful Docker and existing user namespace policy. Platform requests systemd-owned parent slice properties; Docker/runc manages its container scopes using the supported systemd cgroup driver and authorized `CgroupParent`. Do not write Docker-owned child settings independently or grant workloads writable cgroup management.

```text
Host / effective ancestor limits
  platform.slice
    platform-control.slice        # broker, controller, gateway, bounded supervisors
    platform-workload.slice       # aggregate managed workload ceiling
      platform-workload-p123.slice
        docker-<runtime-id>.scope
      platform-workload-p456.slice
        docker-<runtime-id>.scope
```

Illustrative hierarchy: protected sub-pools may be separate units under the control slice; Docker/containerd and runtime helpers also require accounting even outside these slices. Validate actual parent membership and effective ancestor limits, not just requested API fields. Environment budget is durable; cgroup realization is runtime-scoped. All managed jobs, terminals, background processes and threads share the runtime budget. Per-job cgroups are deferred (ADR-0006); future delegation must respect the no-internal-process constraint and place jobs before arbitrary code can fork.

| Mechanism | V1 contract |
| --- | --- |
| CPU quota (`cpu.max`) | Mandatory finite runtime and workload-pool ceilings; project aggregate ceiling. CPU time, not dedicated cores. |
| CPU weight (`cpu.weight`) | Relative sibling priority; verify Docker share translation; no guaranteed minimum allocation. |
| CPU placement (`cpuset`) | Optional admin policy; no exclusive core partitioning guarantee; ordinary real-time scheduling prohibited. |
| Memory (`memory.max`) | Mandatory finite runtime/project/pool ceilings; charged memory includes cache and other accounted usage, not just process heap. |
| `memory.high` | Reclaim/throttling threshold on qualified parent configuration; runtime use only via supported validated mechanisms. Docker memory reservation is not assumed to set it. |
| `memory.low` / `memory.min` | Bounded reclaim protection for critical infrastructure where appropriate, subject to ancestors and system capacity. |
| Swap | No additional workload swap by default; bounded allowance only if qualified. Verify effective `memory.swap.max`; Docker memory+swap semantics are not the raw cgroup value. |
| PIDs (`pids.max`) | Mandatory finite task/thread ceilings at runtime and aggregate levels; new task creation can fail without killing existing tasks. |
| Block I/O (`io.max`, `io.weight`) | Optional qualified backend capability; resolve actual device major/minor and verify direct/buffered I/O behavior. |
| Network bandwidth | Optional host-veth traffic shaping/policing with verified endpoint lifetime; per-project QoS and eBPF deferred. |

Example runtime API inputs: `NanoCpus=2000000000`, `Memory=3221225472`, `MemorySwap=3221225472`, `PidsLimit=256`, `ShmSize=134217728`, authorized `CgroupParent`, private cgroup namespace and no automatic restart. Examples are not production defaults. Verify actual CPU quota ratio, hard memory, swap and PID limits plus parent hierarchy. Missing mandatory controller or mismatched enforcement blocks readiness.

### 8.1 OOM, PID limits and cancellation

CPU throttling is not automatically job failure. Memory pressure may cause reclaim or cgroup-local OOM; one killed process does not prove all tasks are gone. Confirmed runtime OOM closes job admission and triggers reconciliation; retire if reliable supervision cannot be restored. Investigate `memory.oom.group` only via qualified mechanism. Sidecar is outside the workload budget but not immune to host-wide pressure. Never globally disable OOM recovery.

Keep existing job terminal states; record evidence-based reasons (`MEMORY_OOM`, `PID_LIMIT`, `DISK_QUOTA_EXCEEDED`, `DISK_FULL`, `RESOURCE_LIMIT_REVOKED`, `UNKNOWN_TERMINATION`). Exit 137 alone is not proof of OOM, and runtime events alone may not identify a job victim. Correlate identity/generation and kernel/runtime evidence. No blind replay of ambiguous jobs.

Cancellation cannot rely exclusively on spawning `docker exec` processes when the PID budget is full. Use the existing launcher signaling channel when healthy and external Docker-managed termination otherwise. Host-side `cgroup.kill` is an emergency/research path subject to identity/ownership qualification; no arbitrary cgroup authority in sidecars. Retire scope and verify no remaining execution before capacity release.

### 8.2 Storage capacity and I/O are different

ADR-0007 remains authoritative for durable ownership and mount safety. A hard byte or inode quota does not imply an I/O throughput guarantee, and rate limiting cannot prevent eventual disk exhaustion.

- Preferred strict backend: filesystem project quotas for host-directory `StorageResource` byte/inode limits (XFS project quotas are an initial qualification candidate). Map logical resources to filesystem identity and quota project ID; validate imports, ownership mapping, rename, hardlinks, restore and quota-ID retirement. Quota is not authorization to share writable data.
- Persistent quota commitments survive stop/recreate. Bound container writable layers via supported storage driver/backend, or qualified read-only-root profile with bounded writable mounts; Docker writable-layer limits do not cover bind mounts. Bound tmpfs, `/dev/shm`, logs, job-output and staging/caches separately.
- Protect operational SQLite/journal capacity on separate filesystem capacity or demonstrably equivalent protection. Reserve capacity for emergency cleanup and metadata commits. Filesystem free blocks and inodes alone are monitoring signals, not enforcement.
- For strict storage-containment claims require verified quotas and accounting of all supported write paths; unsupported backends may only be offered as explicitly authorized monitoring-only development configurations, with reduced guarantees disclosed.
- I/O limiting depends on actual backing devices, storage stack and cgroup writeback support; measure buffered and direct I/O attribution. Kernel page charges and delayed writeback may remain after task exit.

### 8.3 Output, connection pressure and platform survivability

Bound launcher/broker output buffers, persisted bytes per attempt, client streaming queues, log rotation/retention and gateway connections, buffers, timeouts and file descriptors. Define backpressure, bounded spooling or truncation explicitly; record truncation; no unlimited disconnected-client backlog or bulk output in SQLite. Preserve cancellation/control progress under output saturation (ADR-0006).

Account for network bytes and conntrack utilization; host conntrack exhaustion is not prevented merely by measuring it. Optional bandwidth shaping is bound to verified host-veth identity and retired with it; test ingress/egress direction and interface reuse. Strict per-workload connection-rate/conntrack isolation is deferred pending evidence.

Separate bounded infrastructure pools for broker/controller, supervisors, gateway and maintenance from the workload pool. Protect Docker/containerd, SQLite, firewall and storage-recovery paths. Aggregate workload ceilings plus conservative admission, finite trusted-component budgets, suitable reclaim protection and CPU priority are required. None establishes absolute survivability against arbitrary host processes or kernel-wide failures; validate combined saturation and cancellation responsiveness.

### 8.4 Resource model, observation and updates

`ResourcePolicy` defines permitted limits/defaults. `ResourceBudget` stores project or environment generation, integer CPU millicores/weight, memory/swap bytes, tasks and optional qualified I/O/network limits. Persistent disk quotas stay with storage resources. `ResourceAllocation` commits runtime/start capacity. `ResourceEnforcementInstance` binds observed limits and cgroup identity to runtime generation, budget generation, boot/installation identity and parent hierarchy.

Inspect `cpu.stat`, `cpu.pressure`, `memory.current/stat/events`, `memory.pressure`, swap counters, `pids.current/events`, `io.stat/pressure`, filesystem quota/free-space data and endpoint/gateway counters. Samples carry timestamps and generation/boot identity; discard stale samples, handle counter resets, bound retention. Docker stats presentation may differ from raw kernel accounting. PSI is a pressure signal, not a reservation.

Live CPU quota/weight and authorized memory increases may be supported with reserve-before-increase and verify-after-apply. Memory decreases below usage, PID reductions, swap changes or parent changes require quiescence/recreation where necessary; a lower limit does not instantly terminate extra tasks. Persist intent before any change; charge conservative old/new commitments during ambiguous updates, release reductions only after verified enforcement and accounting for residual consumption. Reject unsupported changes explicitly.

## 9. Host capacity, scheduling and admission (1.5.7)

Admission and kernel enforcement are separate. The internal single-host scheduler decides which valid pending start/resize request may acquire capacity. The kernel enforces ceilings; a reservation in SQLite is a planning commitment, not preallocated RAM or guaranteed CPU cycles. Do not introduce distributed placement, migration or ordinary preemption.

### 9.1 Capacity pools and accounting

**Superseded in part by ADR-0014.** M6 uses three configured quantities: headroom, the control-plane budget, and the workload budget. Sidecars are inside the control budget. The five pool names below are the historical split. M6 also has one CPU quantity per environment, the existing limit, so the separate CPU-request row is not used.

Compute effective capacity from supported host/VM and ancestor constraints, less host/OS/Docker allowances, protected infrastructure and safety headroom. Explicitly budget WORKLOAD, SUPERVISOR, CONTROL, GATEWAY and MAINTENANCE pools without double counting. Charge the actual cost of sidecars, runtime helpers, image pulls/extraction, Git imports, backups and cleanup. Size allowances experimentally. Limit environment count, supervisor count, startup/maintenance concurrency and pending requests. Normally retire sidecar and workload when an environment stops; retaining a stopped physical runtime is an optional optimization requiring fresh admission and revalidation before restart. Retained live sidecars and unresolved effects remain charged.

| Resource | Admission rule |
| --- | --- |
| CPU requests | Sum of requested millicores must fit request pool; request <= limit; no minimum CPU guarantee. |
| CPU limits | Sum of configured limits bounded by the configured overcommit factor times the pool quota; kernel parent ceiling stays fixed. ADR-0014 sets the first experiment at 1.0 and leaves 1.25, 1.5, and 2.0 as unapproved candidates. M6 has one CPU quantity per environment, the existing limit. It does not add a separate CPU request. |
| Memory | Reserve full hard limit; no intentional managed-workload overcommit. Low actual usage does not free reservations. |
| Swap | Reserve full approved bounded allowance; default zero. |
| PIDs/threads | Reserve full task limit; no intentional overcommit; account for ancestors and host task headroom. |
| Durable disk/inodes | Reserve resource quota commitments for their lifetime in qualified strict mode. |
| Ephemeral disk/inodes | Reserve runtime/operation growth and retain charge until physical storage cleanup. |
| Subnets, network slots, aliases, host ports | Explicit discrete reservations; physical Docker/IPAM/socket outcome remains authoritative. |
| Gateway connections/FDs, conntrack | Bounded live consumption where enforceable; monitor shared host pressure, no guaranteed per-project conntrack isolation. |
| I/O and network rate | Qualified enforcement ceilings where supported, not guaranteed minimum performance. |

For the set R of non-released allocations, including preparing, retiring and unknown scopes, under a stable policy:

```text
sum(R.memory_max)  <= workload_memory_pool
sum(R.swap_max)    <= workload_swap_pool
sum(R.pids_max)    <= workload_pid_pool
sum(R.cpu_request) <= workload_cpu_request_pool
sum(R.cpu_limit)   <= alpha * workload_cpu_quota_pool
```

Apply equivalent constraints to configured project aggregates and account for protected infrastructure separately. The effective individual CPU ceiling cannot exceed its own or ancestor ceilings; siblings share ancestor memory and CPU budgets. These are admission invariants, not immunity to host OOM, kernel overhead or external capacity reduction. On shrink below existing commitments mark `OVERALLOCATED`, reject capacity increases, allow cleanup and reconcile/contain; never silently lower recorded commitments.

### 9.2 Filesystem and network accounting

Track capacity per actual backing filesystem, not host-wide disk total. Observe available blocks and inodes, quota usage, pending operations, metadata overhead and safety floor. When starting from observed free space, subtract **unwritten reserved growth**, not full quota commitments again; account for already materialized staging/cache bytes once. Compression, reflinks, sparse data and delayed allocation make exact physical accounting backend-specific. Do not claim guaranteed storage capacity without verified backend enforcement. Deleted/quarantined objects, logs, image layers and backups retain charges until their respective cleanup/retention policy releases them.

Persistent storage binding/quotas, logical networks/subnets and exposure ports can remain reserved while execution is stopped. An attachment slot is a separate transient commitment from its subnet. Limit qualified bridge/endpoint counts independently of address-space size. Recheck actual physical capacity; handle port conflicts and IPAM exhaustion explicitly. Protect operational metadata and emergency cleanup capacity as in ADR-0007.

### 9.3 Scheduler policy and backpressure

**Superseded by ADR-0014.** The V1 scheduler is weighted dominant-resource fairness over charged reservations, with strict FIFO inside each project queue. Round-robin, bounded bypass, and aging are the historical proposal, kept in the next paragraph. They are not the V1 policy.

Use per-project FIFO queues with durable enqueue sequence, round-robin selection among eligible project heads, and bounded bypass of temporarily non-fitting requests. Implement and validate basic FIFO first. Track bypass/aging durably; for an aged, repeatedly skipped request enter protected waiting: do not admit younger competing requests that consume the capacity it needs, while allowing unrelated noninterfering work. Proposed triggers (five bypasses or ten minutes) require measurement. Revalidate protected waiting eligibility; a canceled, invalid, dependency-blocked or permanently unschedulable request must not hold capacity hostage. No partial execution reservations while queued. No guaranteed bounded waiting time because admitted persistent environments may never stop. Full weighted fairness/DRF is deferred for comparison experiments.

Classify requests as `UNSCHEDULABLE` (invalid or cannot fit maximum allowed capacity), `WAITING_CAPACITY`, `WAITING_DEPENDENCY`, `WAITING_PRESSURE`, admitted/provisioning, or canceled/failed with structured reasons. Do not silently reduce resource budgets. Revalidate desired state/spec/budget generation while queued; cancel obsolete requests. One pending start per environment; idempotency key plus request fingerprint; finite per-project/global queue and API rate limits, startup/maintenance concurrency, explicit retry guidance. Separate protected cancellation, fencing and recovery path must not wait behind ordinary starts or require a fresh workload slot.

Job admission is separate: an already running environment's managed job inherits the existing budget, not a second allocation. Require current runtime, verified enforcement/mount/network policy, healthy control path, open admission and no conflicting active managed job. Critical pressure can close new job admission without automatically stopping background services. Future per-job cgroups subdivide rather than duplicate the runtime budget.

### 9.4 Host health and reclamation

Use generation/boot-bound fresh observations: effective limits, `MemAvailable`, memory/CPU/I/O PSI, OOM counters, disk/inode floors, conntrack, infrastructure usage and route/policy health. Usage is a second gate, not a replacement for reservations. ADR-0014 replaces the pressure name `CONSTRAINED` with `PRESSURED` and records the admission effect of each state. `NORMAL` allows ordinary admission. `PRESSURED` pauses new environment starts. `CRITICAL` blocks new workload admission and keeps cancellation, cleanup, and recovery running. `UNKNOWN` fails closed for new environment starts. `OVERALLOCATED` remains the mark for a shrunk pool. Hysteresis and the sustain interval are required configuration. The illustrative thresholds that were written here (memory PSI some avg10 10%/30%, full avg10 1%/5%, conntrack 75%/90%, recovery hold 30 seconds) are not accepted values. High CPU utilization alone is not an emergency.

Reclaim in order: backpressure, safely pause/cancel optional maintenance, remove verified unused ephemeral/cache objects and expired output under retention policy, report and let owner stop environments, emergency audited containment where platform recoverability is threatened. No automatic ordinary eviction, preemption or deletion of durable project storage, Git history or backups. Low CPU usage is not proof an environment is idle or disposable.

## 10. Shared transactional lifecycle and recovery

### 10.1 Persistent records and constraints

Extend the shared domain with `HostCapacityPolicy` (generation, pools, overcommit, concurrency/pressure settings), `HostCapacityObservation` (boot/time/freshness), `AdmissionRequest` (idempotency, project/environment/spec/budget generations, requested capacity, enqueue sequence, bypass/state/reasons), `ResourceAllocation` (runtime generation, policy/budget generation, transient commitments and subsystem reservation references), and `MaintenanceAllocation` (bounded import/pull/backup/cleanup operations). Keep one authoritative reservation owner per resource class.

Use SQLite WAL + FULL synchronization and foreign keys (ADR-0007). Composite same-project foreign keys constrain network/binding/service/exposure references. Enforce private membership and one reserved workload binding, unique normalized alias per logical network, backend identity per daemon/epoch, non-overlapping subnet ranges, unique reserved host listener for supported IPv4 loopback/TCP, one current route per exposure and one conflicting start per environment. Include revoking/unknown reservations in all checks. Future wildcard/dual-stack binds need overlap-aware constraints, not tuple uniqueness alone. Restrict deletion of referenced objects, keep tombstones/stable IDs, operation fingerprints and generation CAS. Use short serialized `BEGIN IMMEDIATE` transactions; never hold them while calling Docker/systemd, filesystem, firewall or gateway I/O. A single privileged broker per managed daemon serializes conflicting effects; replacement must physically fence old authority and resolve already-issued operations. Database leases and generation checks alone cannot revoke Docker credentials or cancel an in-flight external request.

### 10.2 Start/admit protocol

```mermaid
flowchart TD
    A[Durable request] --> B[Validate dependencies and prepare under maintenance budget]
    B --> C{Eligible and host healthy?}
    C -->|No| Q[Wait or reject with reason]
    C -->|Yes| D[Atomic admission allocation and startup intent]
    D --> E[Verify parent budgets and bootstrap policy]
    E --> F[Create sidecar and workload with launcher gate closed]
    F --> G[Verify resource limits, mounts, network, policy and control identity]
    G --> H{Current generations and health permit admission?}
    H -->|Yes| I[Commit READY and open job admission]
    H -->|No or unknown| J[Contain and reconcile]
    J --> K[Verified cleanup before release]
```

1. Resolve persistent dependencies and previous generation fencing; prepare long image pulls/imports under maintenance allocation where possible.
2. In one write transaction validate request/generations, host/project ledgers, fresh health policy, startup slots, sidecar and required ephemeral/attachment commitments. Reserve the entire transient capacity vector, create stable runtime generation/identity and commit operation intent. No side effects before commit.
3. Revalidate before privileged effects; ensure parent limits and bootstrap guard, create verified sidecar/workload under authorized constraints, inspect actual cgroups and physical membership/mounts, verify launcher and session. Commit observed state and recheck admission gates before opening arbitrary workload execution. If health changes during startup, defer or retire safely rather than open admission under stale evidence.
4. Apply failure recovery on ambiguous responses. `ResourceAllocation`: `RESERVED -> PROVISIONING -> ACTIVE -> RELEASING -> RELEASED`, with `RECONCILING`/`BLOCKED` retaining commitments. No heartbeat or timeout-based release. For live resize reserve any increases first, retain conservative commitments for unknown partial changes, release reductions only after verification.

### 10.3 Retirement and dependency ordering

Close job/service admission; revoke/drain exposures and cancel in-flight dials; apply quarantine if required; gracefully stop/cancel managed work according to ADR-0002 and ADR-0006, terminate remaining unmanaged workload processes, retire old runtime and sidecar, resolve outstanding create/start/attach operations. Verify storage/mount fencing (ADR-0007), network endpoint/alias retirement and resource scopes before authorizing conflicting new generation. Release transient compute/supervisor/attachment commitments only with authoritative evidence that the relevant scope and restart authority are gone; keep ephemeral disk charged until its backend object is gone and persistent reservations intact. Residual charges/writeback remain visible to health gate.

Avoid deadlocks with atomic transient reservations, deterministic operation-lock ordering, dependency readiness before admission, no external waits under SQLite write locks and a separately protected recovery path. A queued request cancellation may release no transient capacity; a post-reservation cancellation requires proof that provisioning cannot start or that all effects have been resolved. Timeouts are not proof of absence. No automatic cleanup of persistent data to break dependency waits.

### 10.4 Recovery and restore

On controller restart close admission, verify boot/installation identity, qualified host policy and bootstrap guard; load all committed allocations and intents; inspect Docker, systemd/cgroups, Linux routes/firewall, gateway listener/route state, network/subnet and storage/quota objects. Reconcile exact candidates with expected identities and generations; do not adopt based on name, labels or IP alone. Keep unknown commitments and conflicting effects blocked; resolve, quarantine or retire as appropriate. Reconstruct queues, revalidate pending requests, recompute ledgers and reopen only when relevant health and invariants hold. A missing observation is never proof of absence. A failed sidecar-only startup retains its infrastructure charge. Gateway crash and port conflicts are recovered independently of workload process state.

After backup restore (ADR-0007), introduce a new installation/recovery epoch, fence prior workers/gateway/runtimes and their effects; re-resolve physical networks, subnets, ports, quotas and cgroup paths against the target host. Preserve authorized logical definitions as appropriate but treat old observations/grants/allocations as historical or unresolved until fenced. Restore environments stopped and require explicit new admission; do not blindly replay jobs or provision missing durable data as empty. Capacity and address-pool compatibility must be revalidated.

## 11. Formal V1 invariants

These consolidated IDs are stable ADR-level requirements. They group the phase-local NL/SD/EX/FW/RE/AC invariants; they do not imply that any test has passed. `Potential` includes unresolved in-flight effects, unknown physical state and restartable old authority. The packet and capacity contracts apply to qualified deployments within the threat model and stable capacity policy.

| ID | Invariant |
| --- | --- |
| NET-01 | Every workload network has exactly one project owner; all bindings/services/exposures reference authorized same-project identities. |
| NET-02 | At most one reserved workload binding per V1 environment and at most one per private network; offline has no workload attachment. |
| NET-03 | Distinct reserved or potentially live physical networks cannot have overlapping platform subnet allocations. |
| NET-04 | Only trusted broker authority may create, attach, detach or remove managed physical networks; actual membership matches verified current intent. |
| NET-05 | Workloads never join the protected control network, host networking or arbitrary unsupported network modes; supervisors have no workload membership. |
| NET-06 | Unknown attachments or conflicting operations block unsafe network deletion, binding release, subnet reuse and replacement; logical recreation advances physical generation. |
| NET-07 | Each stable alias has at most one reservation per logical network and at most one potentially advertising runtime; unknown advertisers count. |
| NET-08 | Service endpoints derive from verified attachments and current generations; stale observations cannot establish readiness; DNS is neither authentication nor authorization. |
| NET-09 | Service declaration alone cannot create exposure or authorize a network path. |
| NET-10 | Each listener has an authorized exposure and exclusive supported host-port reservation; local-only never binds wildcard/public addresses. |
| NET-11 | Every usable gateway route targets a verified current service endpoint; at most one authorized active route per exposure; no fallback to unrelated service. |
| NET-12 | Before coordinated endpoint reuse, potential gateway references (routes, in-flight dials, connections, outstanding effects) equal zero; unknown retains reservation. |
| NET-13 | Gateway/health probes cannot accept arbitrary upstream destinations or acquire unrestricted Docker/storage/control authority. |
| NET-14 | Managed connected runtime admission requires verified firewall policy; unknown managed interfaces/endpoints receive no default permission. |
| NET-15 | Direct cross-network, unsolicited inbound and protected host/management paths are denied by default; explicit permitted gateway replies do not authorize new workload connections. |
| NET-16 | INTERNAL denies direct external initiation and external DNS forwarding; INTERNET_ENABLED permits only configured public paths; OFFLINE has no external attachment. |
| NET-17 | Unsupported IPv6/bridge paths and privileged workload network modifications cannot bypass the qualified policy. |
| NET-18 | Current hard-deny/quarantine policy overrides conntrack state; policy is bound to current network/host identity and drift closes affected admission. |
| NET-19 | Every admitted runtime has finite verified CPU/memory/PID limits and authorized hierarchy; descendants cannot escape or modify the budget. |
| NET-20 | Protected components have independent bounded resource envelopes; cancellation must not rely solely on spawning more workload tasks. |
| NET-21 | Unsupported required controls block admission; optional limits and unverified guarantees are not reported as enforced. |
| NET-22 | Every start has durable allocation before external creation; host and project capacity checks are serialized across all committed/potential allocations. |
| NET-23 | Full memory, swap and PID reservations fit configured pools; CPU requests fit request capacity and limits satisfy configured bounded overcommit under stable policy. |
| NET-24 | Runtime, supervisor and ephemeral commitments release only on verified retirement of their respective scopes/backing objects; persistent data quotas, bindings and listener reservations have independent lifetime. |
| NET-25 | Queue, output, provisioning and connection consumption remain bounded; queued work cannot indefinitely hold partial transient admission allocations. |
| NET-26 | Stale required health or configuration observations block new capacity-increasing admission; no silent reduction of requested budgets. |
| NET-27 | Recovery and cancellation retain an independent protected execution path; ordinary capacity reclamation cannot delete project data. |
| NET-28 | All mutating external effects follow durable intent; ambiguity is reconciled rather than blindly retried, and stale broker/runtime/session epochs cannot authorize new execution. |
| NET-29 | OOM and job termination classifications require evidence; no blind replay of ambiguous jobs; CPU throttling alone is not failure. |
| NET-30 | Whole-platform restore fences old physical authority and requalifies host-specific capacity, network and resource mappings before new admission. |

Key predicates: `RuntimeReady = StorageVerified AND NetworkVerified AND FirewallVerified AND ResourceVerified AND LauncherReady AND CurrentAuthorizedAllocation`; `MayAdmit = ValidPolicy AND CurrentGenerations AND DependenciesReady AND HostAndProjectCapacityFits AND InfrastructureFits AND FreshHealthPermits AND PreviousRuntimeFenced`. These are logical gates enforced through durable transactions and external verification, not a claim of one atomic cross-system operation.

## 12. Alternatives considered

| Alternative | Decision and rationale |
| --- | --- |
| Global shared workload bridge | Rejected: large compromise radius and name conflicts. |
| Implicit project-wide membership or environment-owned networks only | Rejected as sole model: explicit project-owned private/shared bindings provide controlled flexibility. |
| Multi-network attachment, host/macvlan/overlay networking | Deferred or prohibited in V1: extra routing, relay and cross-host complexity. |
| Docker-only IPAM / fully custom endpoint IPAM | Hybrid selected: durable subnet control without rebuilding endpoint allocation. |
| Static container IPs | Deferred: address reuse/lifecycle coupling. |
| Custom DNS / standalone registry / service mesh | Deferred: embedded DNS plus catalog meets V1 discovery needs. |
| Docker port publishing as primary exposure | Rejected: runtime lifecycle coupling and weaker dynamic control. Useful comparison baseline. |
| HTTP-only gateway or native tunnel first | Deferred: TCP foundation supports existing tools; SSH remote owner access avoids new tunnel protocol. |
| Docker firewall alone / full replacement | Rejected: insufficient host-path controls / excessive ownership of NAT and bridge mechanics. |
| iptables-only platform guard | Qualified fallback candidate; not a silent downgrade. |
| Docker native nftables backend | Separate future qualification; do not depend on unqualified backend behavior. |
| Domain/content filtering and TLS inspection | Deferred: not enforceable through simple IP/DNS policy; complexity and privacy costs. |
| Docker-only cgroups / fully broker-owned hierarchy | Hybrid selected: aggregate budgets with clear runtime ownership. |
| Per-job cgroups or job-per-container | Deferred: lifecycle, delegation and process-placement complexity; persistent environment remains primary runtime. |
| UID-only quotas / periodic directory-size checks | Not strict primary mechanism: resource identity and enforcement gaps; filesystem project quotas preferred. |
| Usage-only memory admission / unbounded overcommit | Rejected: stale usage and simultaneous growth can defeat capacity safety. |
| Strict reservations for all CPU limits | Conservative comparison baseline; bounded CPU overcommit improves utilization with parent ceiling. |
| Strict FIFO only / unbounded first fit / full DRF | Basic FIFO first; project-aware bounded bypass targets fairness with lower complexity; compare experimentally. |
| Automatic eviction/preemption or distributed scheduling | Deferred/out of scope: persistent services and in-memory state are valuable; single host needs no placement cluster. |

## 13. Consequences, threat model and explicit non-guarantees

Benefits: reusable project connectivity with intentional isolation, stable names across replacement, dynamic private exposure independent of Docker creation, explicit kernel resource budgets, auditable multi-resource allocation, conservative recovery, and a tractable experimental platform.

Costs: more durable records, firewall/compiler and host qualification complexity, gateway copying overhead, clone/storage quotas and infrastructure overhead, less memory utilization, possible capacity-blocked requests, downtime for break-before-make replacement and profile changes, and dependency-aware reconciliation. A stopped environment may retain scarce persistent bindings, subnets and listener reservations. No bounded waiting is guaranteed without preemption or eventual resource release.

Threat model: single owner-controlled Linux host with potentially unsafe workload dependencies. Host administrator, Docker daemon/kernel compromise and arbitrary privileged out-of-band policy mutation are outside the enforced boundary. No strong hostile multi-tenant sandbox claim. Same-network peers can reach listening ports; application authentication matters. Loopback and SSH transport do not automatically confer per-project connection authorization. Authorized internet access permits data exchange; no comprehensive information-flow or domain/content policy. Dynamic DNS caches and unexpected endpoint reuse remain explicit risks; controlled lifecycle fencing is required and stronger unexpected-reuse guarantees must be qualified. Firewall drift detection is not retroactive prevention. CPU/PSI/quota configuration does not by itself guarantee latency, throughput, host survivability or freedom from global OOM. No automatic data repair, job exactly-once, application transaction or disk-loss guarantee beyond ADR-0007.

## 14. Implementation validation gates — all pending

Run tests on an isolated qualified Linux VM with recovery access. Verify actual packet, socket, filesystem and kernel behavior, not merely generated configuration or Docker API acknowledgments. Exercise positive and negative paths; distinguish verified rejection, verified success and unresolved/blocked. Inject failures before/after durable commits, external actions and observations. Preserve experiment versions, exact topology, evidence and results.

| Gate | Acceptance experiments |
| --- | --- |
| VG-01 — Network identity/IPAM | Concurrent normalized subnet allocations; VPN/LAN overlap and late route changes; pool exhaustion; same-project constraints; second private binding; shared peer access; lost create ACK, duplicate/wrong candidates, unexpected default attachment, deletion/reuse with unknown state. |
| VG-02 — Docker/firewall integration | Pin supported kernel, Docker/iptables-nft/systemd/userns profile; inspect hooks, NAT/original destinations and coexistence; positive and negative INPUT/FORWARD/OUTPUT tests, no cross-project access via host/published routes; unrelated host networking not disrupted. |
| VG-03 — DNS and service discovery | Alias uniqueness including generated names, preservation across stop/recreate, fresh resolution after changed IP, stale cache/reassignment documented, no duplicate advertisement, reachability vs readiness and probe expiry, blocked arbitrary health destinations. Observe external DNS boundary for internal networks with UDP/TCP, host-local resolvers, unknown names and search domains. |
| VG-04 — IPv6/bridge and capabilities | Real link-local and same-bridge traffic, ARP/source identity, unknown veth, control-sidecar peer isolation, unauthorized raw socket/admin/cgroup/namespace actions rejected. |
| VG-05 — Exposure routing | Concurrent port allocation and real bind conflicts; local-only access and SSH owner forwarding; transparent HTTP, WebSocket, PostgreSQL and TCP half-close; no recreation; route revocation during dial, bounded drain, gateway crash/port conflict, stale session, coordinated IP reuse; separately test unexpected endpoint reassignment and qualify stronger identity controls or narrow/disable affected exposure. |
| VG-06 — Firewall lifecycle | Continuous prohibited traffic during bootstrap, runtime start, atomic updates, policy tightening, conntrack established-flow revocation, controller crash, daemon restart, host reboot and interface/subnet reuse. Drift removal experiment measures detection/containment window separately. No unauthorized packet during supported controlled transitions. |
| VG-07 — Cgroup hierarchy | Verify systemd slice ownership and Docker cgroup parent, effective ancestor limits, mandatory controller availability, inherited launcher/terminal/child placement and rejection of wrong parent. |
| VG-08 — CPU/memory/swap/PID | Measure quota throttling, sibling weights, aggregate project limits, memory high behavior where supported, hard-limit/OOM and launcher death, swap ceiling, task/thread exhaustion, external cancellation without new workload processes, live resize and ambiguous apply recovery. |
| VG-09 — Storage and I/O | Actual filesystem/device mapping, byte and inode quotas, writable-layer and tmpfs bounds, quota identity/reuse and restore, persistent quota across recreation, direct and buffered I/O attribution, ENOSPC and protected metadata commits. Unsupported limits not advertised as enforced. |
| VG-10 — Platform survivability | Combined CPU/memory/PID/I/O/network/output pressure, bounded log and gateway buffers/FDs, conntrack pressure, broker/sidecar/Docker/firewall recovery responsiveness, cancellation while queue and PID budget saturated; no unintended durable-data loss. |
| VG-11 — Transactional admission | Concurrent last-capacity requests, low usage with fully reserved memory, bounded CPU overcommit, project/sidecar/PID exhaustion, disk/inode/endpoint failures, impossible vs temporarily blocked requests; no double allocation or implicit budget reduction. |
| VG-12 — Crash and fencing | Crash at every reservation/create/verify/release boundary, lost ACK, partial sidecar start, stale broker and gateway epoch, stop/cancel racing start/resize, persistent vs transient allocation release, restore epoch and changed host capacity. No blind retry or early release on UNKNOWN. |
| VG-13 — Scheduling | Compare FIFO, first fit and project-aware bounded bypass on identical traces; queue flooding, per-project FIFO/round robin, aged large request protection, invalid/canceled dependency-blocked heads, non-preemptive no-capacity case. Persist ordering and bypass state across restart. |
| VG-14 — Pressure/reclamation | PSI freshness/hysteresis, concurrent provisioning backpressure, host capacity shrink, metadata/disk floors, cleanup racing new provisioning, emergency path independent of start queue, no implicit eviction or durable resource deletion. |

Use model-based randomized transition testing across network, alias, exposure, firewall, budget and admission ledgers with an independent reference model. Verify invariants after every generated event and failpoint. Benchmark network and gateway throughput/latency, bridge and firewall scale, route revocation, resource enforcement overhead, quota attribution, scheduler latency and SQLite contention, waiting fairness, reserved-versus-used capacity, startup/recovery latency, and cancellation latency under combined pressure. No fixed production thresholds, capacity limits or SLOs are asserted before measurements.

## 15. References and implementation reading

The following upstream documentation supports implementation review; pin exact versions and verify feature availability against the chosen deployment rather than assuming latest documentation matches it.

- Docker bridge networks and DNS: https://docs.docker.com/engine/network/drivers/bridge/ and https://docs.docker.com/engine/network/
- Docker port publishing: https://docs.docker.com/engine/network/port-publishing/
- Docker firewall integration: https://docs.docker.com/engine/network/firewall-iptables/ and https://docs.docker.com/engine/network/firewall-nftables/
- Docker Engine API: https://docs.docker.com/reference/api/engine/
- Docker resource constraints: https://docs.docker.com/engine/containers/resource_constraints/
- Docker user namespace remapping: https://docs.docker.com/engine/security/userns-remap/
- Linux bridge: https://docs.kernel.org/networking/bridge.html
- nftables manual: https://netfilter.org/projects/nftables/manpage.html
- IANA IPv4 special-purpose registry: https://www.iana.org/assignments/iana-ipv4-special-registry/iana-ipv4-special-registry.xhtml
- Moby DNS forwarding issue: https://nvd.nist.gov/vuln/detail/CVE-2024-29018
- Linux cgroups v2: https://docs.kernel.org/admin-guide/cgroup-v2.html
- Linux PSI: https://docs.kernel.org/accounting/psi.html
- systemd resource control: https://www.freedesktop.org/software/systemd/man/latest/systemd.resource-control.html
- XFS quota administration: https://man7.org/linux/man-pages/man8/xfs_quota.8.html
- Linux filesystem capacity: https://man7.org/linux/man-pages/man3/statvfs.3.html
- SQLite transactions: https://www.sqlite.org/lang_transaction.html
- OpenSSH local forwarding: https://man.openbsd.org/ssh
- Dominant Resource Fairness, the paper behind the M6 scheduler in ADR-0014: https://www.usenix.org/conference/nsdi11/dominant-resource-fairness-fair-allocation-multiple-resource-types

## 16. Adoption and follow-up

This ADR does not close implementation qualification. Architecture and requirements restate the contract that is still in force. ADR-0014 supersedes the resource-hierarchy conflict with ADR-0005 and ADR-0006, the §9.3 scheduler, the 1.5 overcommit hypothesis as the value under test, and the pressure name `CONSTRAINED`. Section 8 remains the background for the hierarchy ADR-0014 adopts. Per-job cgroups stay deferred, and the restricted launcher stays the launch path. ADR-0002's shutdown procedure stays in force. Its three termination durations are daemon configuration, and the lab values are not platform defaults. Section 10.3 adds exposure draining and storage, network, and resource fencing around that procedure. The drain deadline is required daemon configuration. The lab fixture is 10 seconds, and it is not a platform default. ADR-0002 records that drain in its shutdown order. Network, exposure, and firewall decisions in this ADR are not superseded.

ADR-0007 remains the storage-ownership contract. Stop-time physical retirement is a proposed V1 refinement of runtime lifecycle, not a rewrite of logical environment semantics.

Do not mark validation gates as passed without reproducible evidence. If a mandatory gate fails, block the unsupported configuration and revisit the mechanism. Keep optional I/O/network shaping, native HTTP previews, public exposure, multi-network/IPv6/multi-host support, strict per-workload conntrack isolation, per-job cgroups, automatic preemption and distributed scheduling out of the initial contract.

## 17. M7 decision record (2026-12-10)

This section records the design direction for M7. It does not accept a firewall backend, compile a numerical default, or mark a validation gate passed. The lab evidence is [`docs/qualification/m7-gate-a-2026-12-10.md`](../qualification/m7-gate-a-2026-12-10.md) and [`docs/qualification/m7-gate-a2-2026-12-11.md`](../qualification/m7-gate-a2-2026-12-11.md). The implementation contract is [`docs/m7-implementation-contract.md`](../m7-implementation-contract.md). ADR-0014 and the M6 qualification record are unchanged. M8 stays out of this decision.

The labels D1 through D10 are local names for this section. They are not ADR numbers and they do not replace VG-01 through VG-14.

### 17.1 Firewall candidate, still unqualified

The candidate stays Docker's iptables backend through iptables-nft, plus platform-owned nftables that the platform does not use to flush Docker's tables. `DOCKER-USER` alone, and Docker's native nftables backend, remain alternatives rather than the implementation target. `cmd/aic-fw` remains the restricted helper: apply, inspect, quarantine, and remove, using one `nft -f` transaction for a platform-owned update. A failed transaction keeps the previous table or the affected workloads stay quarantined.

On the pinned guest, nftables 1.0.9 accepted `inet aic_filter` and `bridge aic_guard` at hook priority `filter - 10`. A drop in that earlier inet forward hook was terminal: Docker's `ip filter` FORWARD chain, which jumps through `DOCKER-CT` established-accept, did not count the dropped packets. An invalid second `nft -f` left the installed table unchanged. `br_netfilter` was not loaded, so same-bridge frames were visible to the bridge family and were not a substitute for it. The guest's `ip6tables` FORWARD policy was ACCEPT. Gate A2 counted inter-bridge and control-network SYNs on a bridge-family prerouting hook and dropped them on bridge input. `inet` filter forward did not count those SYNs. A chain named `fwd` is rejected by nftables 1.0.9 because `fwd` is a keyword. Those observations are evidence about one kernel and one Docker build. The table names, the priority, and the chain order are not compiled platform defaults, and IPv6 denial is not qualified. The bridge-family placement is the hook the compiler must be configured with for that traffic. It is still operator configuration.

### 17.2 Address pools

Section 4.1 stays the allocation rule. The platform reserves a subnet with a real interval check before Docker creates the bridge. Docker allocates the endpoint address inside that subnet. The prefix is operator configuration on each pool. A `/26` and the lab range `10.200.0.0/16` illustrate a fixture. They are not allocator constants. The ordinary default route is not a pool conflict. The control-network subnet is the one Docker assigned on that daemon, read at allocation time, and is not taken from the project pool.

Docker on this guest created a bridge inside the guest LAN. The platform has to reject that overlap before the Docker call. A missing bridge is still not proof that the reservation can be reused. There is no automatic pool expansion and no in-place subnet resize.

### 17.3 Connectivity

The profile belongs to `NetworkResource` because peers on one bridge can relay for each other. `OFFLINE` is the environment mode that uses Docker's `none` network. It is not a bridge profile, and an existing offline environment is not converted by silence.

The initial `INTERNET_ENABLED` hypothesis is public IPv4 TCP 80 and 443 to destinations that are not in the protected set, plus DNS only through the approved path. TCP 22, TCP 25, and UDP 443 are denied. The optional TCP 22 sentence that this ADR used to state is historical and is not the M7 experiment. Same-bridge peer traffic is not restricted to those external ports. The network does not inspect application payloads, filter by domain, or prevent exfiltration. HTTPS may carry arbitrary bytes. Gate A2 counted ICMP echo-request and did not observe echo-reply, destination-unreachable, or time-exceeded. No rate limit was measured. That is not an allow-list. IPv6 paths stay blocked in V1. A container with IPv6 enabled in its sysctl sent no frame. A bridge-family drop counted an injected IPv6 frame. `ip6tables` FORWARD ACCEPT was not the path for that frame.

A revoked permission has to win over connection tracking. One guest observation is that removing the authorized address stopped a later TCP/80 transfer while an ESTABLISHED entry for the previous flow was still present. The selected key is that early drop, before Docker's established accept. Gate A2 also set `ct zone 100` on one new flow. The zone is an additional observation, not the selected key.

### 17.4 Lifecycle vocabulary

The handoff words RESERVED, CREATING, ACTIVE, DELETING, DELETED, and LOST are not a second state machine. They map onto section 4.2 and onto the journal states in `internal/lifecycle` (`PENDING`, `EXECUTING`, `UNCERTAIN`, `SUCCEEDED`, `FAILED`, `ABORTED`):

| Handoff word | Record that already exists |
| --- | --- |
| RESERVED | Network `ALLOCATING`, subnet allocation `RESERVED` |
| CREATING | Network `PROVISIONING` while the journal operation is `EXECUTING` |
| ACTIVE | Network `READY` after the policy check |
| DELETING | `DELETE_REQUESTED`, then `DELETING` |
| DELETED | `DELETED` |
| LOST | Not a network state. A missing bridge is `RECOVERY_REQUIRED` or `DEGRADED`, and the journal operation is `UNCERTAIN` until inspection. Job `LOST` is a different machine. |

Quarantine is a protective condition. It is not added to the network state list. Storage's `QUARANTINED` state is not reused here. Attachment states stay `PREPARING`, `CREATING_RUNTIME`, `VERIFYING`, `ATTACHED`, `DETACHING`, `DETACHED_VERIFIED`, and `UNKNOWN`. `UNKNOWN` blocks reuse.

### 17.5 Names and probes

Section 5 stays the alias grammar: a lowercase DNS label, 1–63 characters, starting with a letter and ending alphanumeric, rejecting `localhost`, `host`, `gateway`, `docker`, `broker`, `supervisor`, `control-plane`, and the prefix `platform-`. Docker container names, hostnames, and short IDs count toward uniqueness. On this guest Docker embedded DNS resolved one live alias and also returned two addresses when two live containers used the same alias. Uniqueness is a platform constraint enforced in SQLite. It is not delegated to Docker.

Service observations stay `UNBOUND`, `STOPPED`, `STARTING`, `REACHABLE`, `READY`, `UNHEALTHY`, and `UNKNOWN`. A container or environment `RUNNING` observation is not one of those. Interval 10 seconds, timeout 2 seconds, and failure threshold 3 are a proposed lab configuration. They are not compiled defaults. Gate A2 measured an alias TTL of 600 with `dig` against Docker's embedded resolver. Busybox `nslookup` still does not print a TTL. A host TCP probe with socket mark `0x414943` reached a workload on this guest, and an unmarked host TCP to the same port did not. Host root can set that mark. The workload's effective capability set has neither `CAP_NET_ADMIN` nor `CAP_NET_RAW`, so the workload cannot set the mark. Gate A2 incremented a `socket cgroupv2` counter for a probe cgroup the workload does not own. The selected probe identity is `cgroupv2`. `OFFLINE` has no network probe. Probes do not restart a process, withdraw DNS, or balance load.

### 17.6 Changes that are live and changes that retire a runtime

Service declarations and readiness settings are live and versioned. `INTERNET_ENABLED` to `INTERNAL` is live only when qualification shows that existing external connections and external DNS forwarding are gone. This guest has no `docker network update --internal`; the internal flag is fixed at create. Until a live restriction is proven, the operation quarantines and recreates every affected runtime. `INTERNAL` to `INTERNET_ENABLED`, a binding change, and an alias change retire the runtime and wait until the old attachment and advertisement are gone. A subnet change is a new logical network. Project ownership does not change. Emergency quarantine is immediate. Shared-network policy applies to every member. Success is the inspected revision, not the request.

### 17.7 What still blocks implementation

Events are hints and are checked against Docker, nftables, and netlink state. A 30 second reconcile period is a hypothesis, not a compiled default. `aic network inspect` is an example of a command name, not an API commitment. Drift detection does not prove that no packet left during a gap. A privileged host administrator is outside the threat model, and a host-level ruleset flush is not claimed as continuously covered.

Gate A2 narrows the blockers. It does not accept the gates.

- Inter-bridge and control-network SYNs are enforced with a bridge-family rule. The lab observation is bridge prerouting. `inet` filter forward does not see those SYNs. The hook text is operator configuration.
- `INTERNAL` still includes Docker's create-time `--internal` flag. Live profile restriction is still quarantine and recreate. `docker network update --internal` is not a flag.
- IPv6 connectivity stays out of scope. A bridge-family drop counted an injected frame. A container sysctl did not emit one. `ip6tables` FORWARD ACCEPT is not a covered enforcement point.
- Fail-closed boot is a unit ordered before Docker, with `Requires=` so Docker does not start when the unit fails, loading both an inet table and a bridge table. One reboot captured an empty eth0 file while the forward drop counter moved. The table names and the priority remain operator configuration.
- `INTERNET_ENABLED` embedded DNS on this guest forwarded a cold unique name only to `192.168.121.1:53`. The approved resolver is operator configuration. The alias TTL observed for Docker embedded DNS was 600.
- ICMP has no allow-list. Echo-request was the only type counted.
- Probe identity is `cgroupv2`. Conntrack identity is the early drop. A zone mark was observed and is not the selected key.
- A per-port allow that matches the legitimate MAC was not demonstrated. An unknown veth with a foreign MAC was counted by a bridge spoof rule.
- Docker created a subnet that overlaps the guest LAN, so the platform rejects that overlap before the Docker call.

No hook priority, prefix, probe period, or resolver address from this record is a compiled default. The clean run is `docs/qualification/m7-2026-12-12.md`. Section 18.5 records which checks that run accepted. VG-05 was later recorded in `docs/qualification/m8-2026-12-24.md`.

## 18. Consolidated M7 decisions (2026-12-11)

This section is the M7 behavior contract. It does not compile a numerical default, accept the VG-06 drift window, or start M8. The clean lab run is `docs/qualification/m7-2026-12-12.md`. Where this section names an earlier sentence, that sentence stays as history and this section wins for new behavior.

### 18.1 Supersessions

- Section 7.1 and section 17.3 allowed "bounded ICMP" whose types were unqualified. External ICMP is denied. No type, direction, or rate is added until a later amendment records a list qualified on the pinned lab.
- Section 17.5 treated `REACHABLE` as the TCP probe result and `READY` as the HTTP result. A current endpoint's probe observation is only `UNKNOWN`, `READY`, or `UNHEALTHY`. A completed TCP handshake and a configured HTTP success are both valid successes. `UNBOUND` and `STOPPED` remain catalog states when no current endpoint exists. The probe worker does not write `STARTING` or `REACHABLE`. The existing SQL check keeps those names so stored rows remain readable.
- A security hint is not delayed until the operator reconcile period. The hint starts inspection. The period remains the fallback when no hint arrives and when an event subscription is lost.
- `ATTACHED` records a verified physical attachment. It does not authorize traffic and it does not admit a managed job. Authorization is a separate column.

### 18.2 State transitions

Network states stay `ALLOCATING`, `PROVISIONING`, `READY`, `DEGRADED`, `RECOVERY_REQUIRED`, `DELETE_REQUESTED`, `DELETING`, and `DELETED`. Quarantine is not a network state. Profile replacement does not add a state. It uses `READY` or `DEGRADED` to `RECOVERY_REQUIRED`, then `PROVISIONING`, then `READY` only after the new bridge and policy are verified. A failed replacement stays `RECOVERY_REQUIRED` and quarantined. The logical network id, subnet reservation, bindings, and service definitions stay.

The accepted network transitions are the ones already enforced by `network_resource_transition` in `migrations/007_m7.sql`. An unlisted transition is rejected. `PROVISIONING` to `DELETE_REQUESTED` is unlisted. An unverified create is not deleted by inventing that edge. Its reservation stays occupied.

Subnet states stay `RESERVED`, `ALLOCATED`, `RELEASING`, `RELEASED`, and `BLOCKED`. `BLOCKED` is the occupied uncertain reservation. Only `RELEASED` may overlap another allocation. Release is reached only from `RELEASING`, and only after the bridge, attachments, endpoint permissions, and policy references are verified gone. Timeout, a missing response, or a failed inspection does not release.

Attachment lifecycle states stay `PREPARING`, `CREATING_RUNTIME`, `VERIFYING`, `ATTACHED`, `DETACHING`, `DETACHED_VERIFIED`, and `UNKNOWN`. Authorization is a second field:

| From | Event | To |
| --- | --- | --- |
| `PENDING` | verified current identity and policy | `AUTHORIZED` |
| `PENDING` | uncertain | `UNKNOWN` |
| `AUTHORIZED` | revoke | `REVOKING` |
| `AUTHORIZED` | uncertain | `UNKNOWN` |
| `REVOKING` | verified absent | `REVOKED` |
| `REVOKING` | uncertain | `UNKNOWN` |
| `UNKNOWN` | verified current identity and policy | `AUTHORIZED` |
| `UNKNOWN` | revoke | `REVOKING` |
| `UNKNOWN` | verified absent | `REVOKED` |

`REVOKED` has no outgoing transition. A later attachment is a new row. No accept rule is emitted unless the interface index, MAC, and IPv4 are all present. A name or address match without an interface index is not authorization.

Quarantine records use their own states. A row is inserted as `REQUESTED`. `ENFORCED` is reached only from `ENFORCING` or `RECOVERING` after the kernel drop is verified. `RELEASED` is reached only from `RECOVERING` after release is verified. Restart does not delete a row and does not clear the admission flag while any row for that resource is not `RELEASED`.

| From | Event | To |
| --- | --- | --- |
| `REQUESTED` | apply | `ENFORCING` |
| `REQUESTED` | apply or verification failed | `ENFORCEMENT_FAILED` |
| `REQUESTED` | release before apply | `RECOVERING` |
| `ENFORCING` | verified drop | `ENFORCED` |
| `ENFORCING` | verification failed | `ENFORCEMENT_FAILED` |
| `ENFORCED` | re-apply | `ENFORCING` |
| `ENFORCED` | verification failed | `ENFORCEMENT_FAILED` |
| `ENFORCED` | release intent | `RECOVERING` |
| `ENFORCEMENT_FAILED` | retry apply | `ENFORCING` |
| `ENFORCEMENT_FAILED` | fallback or release | `RECOVERING` |
| `RECOVERING` | isolation verified | `ENFORCED` |
| `RECOVERING` | fallback failed | `ENFORCEMENT_FAILED` |
| `RECOVERING` | release verified | `RELEASED` |

Application health is not a quarantine reason. The `network_resources.quarantined` flag is derived from non-`RELEASED` rows. It is not a second reason list.

Journal states stay `PENDING`, `EXECUTING`, `UNCERTAIN`, `SUCCEEDED`, `FAILED`, and `ABORTED`. `SUCCEEDED` for a network create means the bridge identity matched and the policy verification succeeded. Docker's acknowledgement alone is not that state.

### 18.3 Firewall objects and identity

Three platform-owned nftables object sets exist: boot, quarantine, and operational. An operational update must not flush the boot or quarantine set. No chain uses a host-wide `policy drop`. Unrelated host traffic stays on `policy accept` plus explicit drops for managed bridge names, managed prefixes, and verified endpoint identities.

The boot set matches the operator bridge-name prefix, because an interface index does not exist before Docker creates the bridge. The operational set drops that same prefix and drops each managed source prefix. The boot set is removed only in a later transaction, after the operational rules have been listed and checked. Until that check passes, connected admission stays closed.

The boot and quarantine sets match the bridge itself (`ibrname`) in the bridge family. In that hook the input interface is the container's port, so a match on the input interface name does not see a frame between two containers on one bridge. Each load of a platform set replaces the earlier one in a single transaction, so loading it twice gives the same rules. The quarantine set also covers host input and output.

An accept for a workload or sidecar is emitted only for a current interface index, source MAC, and IPv4. A later interface that reuses the name gets a new index, so the old accept does not match. That is the fail-closed reuse rule. It is not a passed VG-04 result until the pinned lab shows unplanned removal and reuse.

Same-bridge workload peers may use any TCP or UDP port, including 22, 25, and UDP 443. Those ports stay denied for external traffic. Protected destinations are matched before external accepts and before any established-state accept. `INTERNAL` uses Docker's create-time internal flag. Live `docker network update --internal` is not available, so a profile change is the generation replacement in section 18.2.

The probe path may be allowed only for the operator cgroup path, and only toward a verified endpoint address and port. The worker does not dial on a substring of `/proc/self/cgroup`. No cgroupv2 match level is compiled in. The compiler emits a probe accept only when the operator supplies that level. The M7 close run supplied no level, so the probe accept was absent and the worker did not dial. `aicd` sends the probes, so the operator path is the cgroup of `aicd` itself. Section 18.7 records the lab path and level. They are fixture configuration and not compiled defaults. The match has not been shown.

### 18.4 Requests, names, and probes

Create idempotency is `(project_id, operation_type, idempotency_key)` stored before the bridge exists. The journal's `(scope_type, scope_id, idempotency_key)` unique key is not that tuple, because `scope_id` is the new network id. The same key and payload return the existing resource and do not reserve a second subnet. A different payload is rejected.

Bridge device names use the operator prefix plus a stable suffix. The logical network name is not used as the device name. The prefix is required configuration. `aicbr` in the lab fixture is not a compiled default.

Probe interval, timeout, success threshold, failure threshold, freshness, concurrency, body limit, cgroup path, and reconcile period are required operator configuration. A result becomes `READY` or `UNHEALTHY` only at its threshold. Below the threshold the previous state remains while it is fresh. An inconclusive probe, a missing worker identity, or an expired observation is `UNKNOWN` and clears both streaks. Health failure does not remove an alias or quarantine a network.

One service definition per environment. An alias change is refused while a reservation is held. Replacing a stopped alias waits until a later, explicit operation can show the old advertisement is gone. This section does not implement that replacement by releasing the old name first.

### 18.5 Validation gates and blockers

VG-01 through VG-06 keep the definitions in section 14. They are not renumbered.

| Gate | M7 scope | Verdict |
| --- | --- | --- |
| VG-01 | Network identity, IPAM, overlap, exhaustion, same-project bindings, lost create, deletion under unknown state | PASS for the checks named in `docs/qualification/m7-2026-12-12.md` |
| VG-02 | Pinned Docker and firewall integration, positive and negative path tests, unrelated host traffic | PASS for the checks named there |
| VG-03 | Alias ownership, embedded DNS, readiness distinct from reachability, internal DNS boundary | PASS for the checks named there |
| VG-04 | Bridge identity, ARP, unknown veth, interface reuse, IPv6 deny, capabilities, sidecar isolation | PASS for unknown veth, injected link-local IPv6, and the capability checks named there. Unplanned interface reuse was not run then. It passed in `docs/qualification/m9b-2026-12-29.md`. |
| VG-05 | Exposure routing. This is M8. It is not implemented here | NOT_RUN in the M7 record. Later recorded in `docs/qualification/m8-2026-12-24.md`. |
| VG-06 | No unauthorized packet on supported bootstrap and policy transitions. Drift detection is a separate measurement | PASS for boot-guard install, boot-guard removal after verification, and daemon restart, as named there. Host reboot was not run then. It passed in `docs/qualification/m9b-2026-12-29.md`. The drift limits are recorded in section 18.6. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`. |

Section 18.6 records the detection, containment, and recovery limits. Those limits were chosen before the measurement. The VG-06 drift measurement passed and is recorded in `docs/qualification/m9b-2026-12-29.md`.

These also stay open: `DOCKER-USER` alone and Docker's native nftables backend, and boot ordering across a Docker socket activation. Resolver confinement on `INTERNET_ENABLED`, unplanned interface reuse on the pinned kernel, and the cgroupv2 probe match on the pinned nftables passed in `docs/qualification/m9b-2026-12-29.md`. The recorded checks used iptables-nft plus platform nftables. An internal-network lookup did not leave the host. A failed check blocks the affected admission. It does not widen the policy.

The clean run is the M7 record. Section 18.6 does not close the drift window. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8.

### 18.6 Drift window, port pool, and the lab probe level (2026-12-12)

This section records decisions. It does not record a passing measurement.

The drift clock starts when the unauthorized change happens. Detection, containment, and recovery are three different deadlines.

| Limit | Deadline | What must be true |
| --- | --- | --- |
| Detection | 10 seconds after the change | The platform has recorded that the inspected state disagrees with the desired state. |
| Containment | 15 seconds after the change | A quarantine drop is present in the kernel, and the quarantine row is `ENFORCED`. This is 15 seconds from the change, not 15 seconds after detection. |
| Recovery | 60 seconds after containment | The network is either restored under a verified policy, or it remains quarantined. Admission stays closed until the restoration is verified. |

Both recovery outcomes pass. An unsettled state at the recovery deadline fails. Reopening admission before the restored policy is verified fails. A missing observation, or a drop that was requested and not seen in the kernel, does not satisfy containment.

The two changes are separate experiments. A pass on one does not accept the other.

- A platform firewall rule is deleted or replaced.
- The bridge is replaced by a different Docker network.

The lab reconcile period of 30 seconds does not meet the 10-second detection limit. An implementation that keeps that period cannot pass this measurement. Section 18.7 gives drift inspection its own period. The limits are not taken from a later observation.

The exposure port pool and the planned-shutdown drain deadline are required daemon configuration. A missing value refuses that configuration. The lab fixture is ports 20000 through 29999 and a drain deadline of 10 seconds. Those values are not compiled in. Explicit approved ports remain allowed. ADR-0002 step 1 is the shutdown order that uses the drain deadline. The M8 guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8.

The compiler emits a `socket cgroupv2` match only when a level is supplied. The M7 runner does not supply it. Section 18.7 replaces the path and level this section first named. The match is not accepted by this section. It passed in `docs/qualification/m9b-2026-12-29.md`.

### 18.7 Containment, repair, resolver, and probe identity (2026-12-24)

This section records the M9b decisions. It does not record a passing measurement.

**Containment scope.**

| Finding | What is quarantined |
| --- | --- |
| A platform-owned table, chain, or rule differs from the last verified ruleset | Every managed network |
| A managed network is missing, or its Docker identity differs | That network, by bridge name and by subnet |
| The narrow quarantine cannot be confirmed in the kernel | Every managed network |
| Docker or nftables gives no answer for the stale limit | Every managed network whose state is unknown |

The ruleset comparison is exact. It covers hooks, priorities, chain policies, and every rule, and it ignores counters and handles. Coverage of the required rules is not enough, because an added accept would pass.

**Drift inspection settings.** The interval, the timeout of one inspection, and the stale limit are required daemon configuration. They are not compiled defaults. The lab fixture is 3 seconds, 3 seconds, and 10 seconds. Startup refuses values that cannot meet the limits: the interval plus the timeout is at most 10 seconds, the interval plus two timeouts is at most 15 seconds, and the stale limit is at most 10 seconds and at least the timeout. No answer is unknown, not drift. New connected starts stop at once. Traffic is quarantined when the stale limit has passed since the last good inspection. It is released when an inspection succeeds and the identity matches. A mismatch at that point is drift.

The inspection has its own loop. The last verified operational digest and the host boot id are stored, so a change made while `aicd` was down in the same boot is seen on the next start. Counters and handles are not part of the digest.

**Repair.** Damaged platform rules are rebuilt from the database, read back, and compared. The rebuild deletes and recreates the operational tables in one transaction. Flushing rules would leave a changed chain hook or priority in place. The quarantine is removed last, and only after an exact match. A replaced bridge stays quarantined and is reported. The platform does not change or remove the foreign bridge. `aic network recover <id>` is the explicit repair. It is refused while the foreign bridge exists, while an attached environment is not stopped, while the saved subnet overlaps a host route, or while a backup holds the barrier. It recreates the network on its saved subnet under a new generation, replaces the stopped containers that name the old network, verifies the policy, and then releases the quarantine. Project storage is not changed.

While a backup holds the barrier, detection and quarantine continue. Repair waits.

**Host boot.** Open quarantines are installed again and the operational policy is rebuilt and verified before the boot guard is removed. If either step fails, the boot guard stays and connected environments do not start.

The step was implemented on 2026-12-25 with this order. It runs each time `aicd` starts, and again when the boot guard returns under a running `aicd`:

1. Every settled network is inspected. A missing or different bridge is drift, and that network is quarantined. No answer from Docker stops the step.
2. Every saved endpoint is compared with the live interface. An endpoint whose interface index, bridge, MAC address, or address differs gets no accept, and neither does its gateway grant. After a reboot no saved endpoint matches. After an `aicd` restart the running ones do, so they keep their connections.
3. The open quarantines are installed and read back. If the narrow block is not confirmed, every managed network is blocked and the step fails.
4. The operational policy is applied and read back.
5. Quarantines caused by the platform's own rules (`policy_unverified`, `boot_guard`, `endpoint_unverified`, `policy_drift`) are released. Those about the bridge (`drift`, `bridge_mismatch`, `bridge_unverified`) stay until `aic network recover`. `inspect_unknown` is released when an inspection succeeds.
6. The boot guard is removed.

After a failure `aicd` keeps running and repeats the step on the reconcile period. Environments without a network start. `aic env status` reports that a connected environment waits for the firewall. With no managed network the guard stays until the first one is verified. A stored `VERIFIED` policy does not open a start by itself.

**Approved resolver.** Every workload container is created with the approved resolver as its only upstream and without the host's search domains. Both are read back before the container starts. A container created with another resolver is not started and needs a recreate. A loopback, unspecified, or multicast resolver is refused. The firewall rule for the resolver stays as the second layer. DNS over permitted HTTPS is still not prevented. On the pinned Docker, an empty search list still inherits the host search domains, so the container is created with DnsSearch `.` and inspect must show that form before start.

**Probe identity.** `aicd` sends the probes. The lab path is `/platform.slice/platform-control.slice/aicd.service` at level 3. This replaces `/aic.slice/aic-probe.service` at level 2, which named a process that does not exist. An accept is emitted for each verified endpoint address and port that has a probe. A separate probe process was rejected, because `aicd` already holds Docker and firewall authority. On the pinned nftables, that accept is an `OUTPUT` rule, the matching `INPUT` established reply is required because `managed_terminal` drops the managed source, a `FORWARD` accept is not required for that handshake, the listed cgroup path has no leading slash, the JSON listing omits the level, and the cgroup path must exist before the rule is installed. With a level supplied, `OUTPUT` drops that verified address and port unless the packet matches the probe cgroup or a gateway grant.

## 19. M8 exposure gateway choices (2026-12-20)

This section records the implementation choices for M8. The guest checks are recorded in `docs/qualification/m8-2026-12-24.md`. That run closes M8. The stronger FR-84 no-misdelivery claim stays unwritten. The port pool, drain deadline, gateway user, gateway socket, connect timeout, idle timeout, and grant lease stay required daemon configuration. A missing value refuses exposure configuration. The lab fixture remains ports 20000 through 29999 and a drain deadline of 10 seconds. Those values are not compiled in.

### 19.1 Gateway control channel

`aic-gateway` dials `aicd` on a dedicated Unix socket. The CLI socket stays the owner control API. `aicd` accepts the gateway stream only when Linux `SO_PEERCRED` reports the configured gateway user id, and it rejects user id 0. Each accepted `Hello` stores a strictly higher `gateway_session_epoch` and the current `installation_epoch`. A stale epoch is rejected. The authenticated peer process id is retained for emergency physical fencing. Mutual TLS is not added for this host process while sidecar certificate renewal stays open.

The schema is `proto/gateway/v1/gateway.proto`. Every grant, bind, drain, and revoke carries the installation epoch, the gateway session epoch, the exposure and route identity, the runtime and network generations, and one verified endpoint.

### 19.2 `aic expose`

`aic expose <alias> <container-port>` looks up an existing `ServiceDefinition` and alias reservation. It does not declare a service. A missing service, a container port that does not match the definition, or an alias that matches more than one network is rejected. The command creates or re-enables the `ServiceExposure` and returns the stable host port. A later call with the same service returns the same published port. `aic exposure list`, `get`, `disable`, and `delete` inspect and retire an exposure.

### 19.3 Route activation

The listener is reserved when the exposure is enabled. The route is installed when the exposure is `ENABLED`, the listener bind is verified, the attachment is `ATTACHED` and `AUTHORIZED`, the `ServiceEndpoint` is current, and the kernel `GatewayDestinationGrant` is verified. `READY` stays a health observation. It is not authorization. `service_endpoints` rows are written from the verified attachment and retired when that attachment detaches or the runtime stops.

### 19.4 FR-84 and kernel isolation

The gateway user id is the kernel identity. Host `OUTPUT` accepts a gateway packet only toward a current grant, then drops every other packet from that user id. Host `INPUT` accepts a gateway reply only for a current grant and only as established or related traffic, before the managed-bridge input drop. Removing a grant removes both directions, including an established flow. Loopback replies from the gateway to a client on `127.0.0.1` are a separate accept.

V1 keeps the narrowed FR-84 claim: managed retirement is mandatory, and unobserved Docker address reuse is not claimed to be identity-safe. VG-05 records the unexpected-reuse packet result. An optional bridge `output` match on interface index, destination MAC, and destination address may be qualified on the pinned guest. Until that measurement passes, the stronger no-misdelivery claim stays unwritten. Workload TLS identity is outside M8.

### 19.5 Records, drain, and recovery

The durable records are `ServiceExposure`, `ListenerReservation`, `ExposureRoute`, and `GatewayDestinationGrant`. Environment stop, delete, and recreate persist an `exposure_drains` row with the drain deadline then in force. That drain is ADR-0002 step 1 and runs before job cancellation and before the runtime stop. A gateway restart receives a new session epoch, rebinds reserved listeners, and receives fresh grants. It does not reload a saved route table. A grant or a revoke is complete only after the gateway acknowledgement and an inspection of the socket, the kernel grant, or the remaining connections. Unknown gateway state keeps the port reservation. A published port that is occupied on recovery is `PORT_CONFLICT` and is not reassigned.

## 20. Host route conflict after a network is ready (2026-12-29)

This section records the recovery rule for a host route that later overlaps a managed network. It does not change the Status line, and it does not accept a qualification gate.

When drift inspection or startup finds that a settled network's saved subnet overlaps a host route other than that network's own connected bridge route, the platform moves the network from `READY` to `DEGRADED` and quarantines it with reason `route_conflict`. New connected admission on that network is denied. Exposure grants for that network are retired. The managed bridge's own connected route is not a conflict. A missing route table is unknown, not a conflict. A conflict observed on a retired generation is ignored. A drifted bridge stays on the existing drift path and is not also classified as a route conflict.

The quarantine is not released when the overlapping route later disappears. Automatic release on a flapping route could reopen a network without review.

`aic network recover` is the operator repair. It refuses while an attached environment is not stopped, while the saved subnet still overlaps a host route, while a foreign bridge exists, or while a backup holds the barrier. After a verified rebuild it releases a `route_conflict` quarantine together with the bridge quarantines.

Recover requires an open quarantine with reason `drift`, `bridge_mismatch`, `bridge_unverified`, or `route_conflict`, or state `RECOVERY_REQUIRED` or `PROVISIONING`. A route conflict alone is enough, because it leaves the managed bridge in place and creates no bridge quarantine. The rebuild keeps the saved subnet and uses a new generation, as it does for a bridge quarantine.
