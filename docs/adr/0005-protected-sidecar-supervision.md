# ADR-0005 — Protected Sidecar Supervision and Execution Boundaries

**Status:** Accepted as primary V1 architecture; process-launch mechanism and security guarantees pending validation  
**Scope:** Single Linux host, owner-controlled workloads; not a hostile multi-tenant sandbox  
**Related:** ADR-0001, ADR-0003, ADR-0004, ADR-0006, ADR-0007, ADR-0008

## Context

ADR-0003 originally proposed an in-container job supervisor as the preferred prototype. We subsequently evaluated the consequences of placing trusted supervisor credentials and job-management state in the same container as arbitrary developer commands. We chose to **separate trusted supervisor control from workload processes** while retaining long-lived environments, first-class child jobs, graceful cancellation, and durable recovery metadata.

A sidecar is not automatically a sufficient security boundary: it must still launch and terminate processes in another container without receiving unrestricted host privileges. This ADR fixes the component and authority boundaries; the exact secure process-launch path remains a separate open engineering decision.

## Decision

**Each V1 execution environment is represented by separate protected supervisor and workload containers**, coordinated by a trusted host execution worker with a **restricted execution-broker interface**.

- **Control plane:** authoritative environment/job desired state, job admission, lifecycle operations, ownership and reconciliation.
- **Execution worker / broker:** sole holder of privileged container runtime authority; validates operation scope and environment/runtime identity; mediates runtime creation, process launch/cancel/inspect and cleanup.
- **Protected supervisor sidecar:** connects outbound to its assigned worker over the reverse gRPC design in ADR-0004; manages job-control protocol, execution evidence, and local session/journal handling. It has **no unrestricted Docker socket**.
- **Workload container:** runs project commands, interactive shells, services, and child processes with restricted runtime privileges. It receives project-authorized mounts, networking, and environment resource constraints but not supervisor secrets.

One logical environment thus owns a *runtime grouping* of a supervisor sidecar and a workload container. Logical environment identity must not be equated to either container ID.

### Trust and privilege boundaries

1. Workloads cannot issue Docker daemon commands or invoke privileged host operations.
2. Sidecar credentials and supervisor journal/control files are not available through workload mounts, variables, or shared writable directories.
3. The sidecar cannot access the Docker socket or freely control other runtimes.
4. The worker verifies `environment_id`, `runtime_instance_id`, generation, job attempt, and allowed operation for each broker action; supplied IDs are not trusted at face value.
5. Host-level authority is confined to the worker/broker with a narrow, auditable interface.
6. Sidecar/network separation must not be confused with proof of isolation against malicious kernel-level attacks.

### Secure job launching — deliberately undecided

We considered three implementation directions:

**(1) Worker-mediated Docker Exec:** Worker validates the job spec and starts it inside the workload container using the runtime API. This is simple but requires additional process-tree containment, cancellation, durable exit evidence and crash recovery.

**(2) Restricted workload-side launcher:** A minimal unprivileged process in the workload container receives narrow execution instructions via a broker-mediated mechanism. Better direct process tracking, but requires a secure protocol, launcher hardening, credentialless job-facing design, and a deliberate launcher failure policy.

**(3) Host-level namespace/cgroup process control:** Potentially powerful, but carries significant complexity and privilege risk from namespace entry and direct process manipulation.

**No approach is finalized here.** The sidecar must not gain unrestricted Docker or host namespace capabilities simply to make job launching convenient.

### Namespace and cgroup policy

- Use independent workload and supervisor mount/filesystem boundaries; do not expose sidecar secrets to the workload.
- Prefer distinct PID namespaces. Sharing a PID namespace gives visibility, not automatic authorization to signal or launch processes in the correct other namespaces.
- Do not depend on `nsenter` with unrestricted host privileges as a V1 default.
- Enforce CPU/memory/process limits at the workload-container level using runtime-managed cgroups on supported hosts.
- Dedicated per-job cgroups and reliable termination of deliberately escaping descendant processes require targeted experiments; process groups alone are not an adversarial containment boundary.
- Keep workload containers unprivileged by default, avoid host networking/host PID sharing, and minimize Linux capabilities and mounts.

### Lifecycle and cancellation

- The environment's start/stop/recreate operations coordinate **both** the supervisor sidecar and workload container.
- Before environment stop, the control plane closes job admission durably; the worker requests graceful cancellation of the active managed job, waits for observed termination or escalation, then stops the workload runtime and sidecar.
- A cancellation request alone is not a completed cancellation. Job status reflects observed evidence.
- No new externally admitted jobs begin after the stop admission boundary.
- A runtime stop must not remove project-owned durable files or volumes.
- V1 retains one active managed job per environment; terminals are separate sessions.

### Failure recovery

- **Worker crash:** An already-running job can continue if sidecar and execution path remain healthy; sidecar reconnects via ADR-0004 and reconciles attempt/journal state. No automatic duplicate execution after ambiguous launch.
- **Sidecar crash:** Mark supervisor unavailable and initiate an explicit environment recovery/stop policy. The workload may still be alive; unlike a PID-1 in-container supervisor, sidecar exit **does not automatically terminate the workload container**. The worker must inspect and safely reconcile or terminate the workload.
- **Workload crash:** The worker inspects the workload container; sidecar/control plane reconcile terminal job outcomes from available evidence or use `LOST` when authoritative result is unavailable.
- **Control-plane crash:** Durable desired state and operation records are recovered on restart; workers must not interpret a missing control-plane connection as a command to rerun jobs.
- **Host reboot:** Rediscover runtime groups, reconcile incomplete operations and attempt records, and preserve only explicitly durable project data.
- **Unknown state:** Never report `STOPPED`, `CANCELED`, or `SUCCEEDED` without supporting observation. Prevent stale-generation status updates from overwriting newer state.

### Observability

Track the two runtime components independently: supervisor connection/health, workload running/stopped state, active job attempt identity, broker operations, and recovery status. A healthy sidecar does **not** prove that the workload container or application is healthy.

## Alternatives and trade-offs

| Design | Advantages | Risks/Costs | Decision |
| --- | --- | --- | --- |
| Supervisor inside workload container | Direct child supervision, simpler lifecycle | Management credentials share workload runtime boundary; image bootstrap assumptions | Not primary V1 design; historical candidate in ADR-0003 |
| Protected sidecar without broker | Separates secrets | Does not inherently possess secure process-launch/termination authority | Rejected as incomplete |
| Protected sidecar + trusted worker/broker | Stronger separation of management identity and privileged runtime operations | Two runtime components, broker protocol and more complicated recovery | **Selected V1 architecture** |
| VM/microVM isolation | Potentially stronger isolation against hostile code | Higher operational and implementation complexity | Future research, not V1 commitment |

## Consequences

**Benefits:** explicit trust boundaries; no Docker socket in the sidecar or workload; cleaner separation of control-plane evidence from user execution; sidecar independently reconnects using ADR-0004.

**Costs:** secure launching across containers is harder; workload and sidecar have separate failure modes; two runtimes per environment increase overhead; cleanup and state reconciliation require both component identities.

## Threat-model limit

V1 targets owner-controlled projects on a self-hosted machine. It attempts to prevent accidental interference and reduce the effect of compromised dependencies, but **does not claim safe execution of deliberately hostile code or hard multi-tenant isolation**. A protected sidecar is not a replacement for a stronger kernel/VM security boundary.

## Deferred or unresolved

- Concrete broker-to-workload job-launch and process supervision implementation. ADR-0006 later selects the restricted launcher and Docker Attach direction. Its verification gates have not been passed, and its process-containment limits remain open.
- Whether a restricted in-workload launcher is required and how it authenticates the broker without exposing reusable management credentials.
- Per-job process-group/cgroup containment, PID reuse protection, cancellation and exit-result guarantees.
- Sidecar/workload startup ordering, liveness policy and exact journal durability.
- Runtime provider selection and compatibility constraints beyond the initial Docker candidate.
- Hostile-code isolation and distributed worker failover.

## Validation required

1. Prove workload code cannot access supervisor identity material or Docker authority.
2. Prove sidecar A cannot control workload B and broker rejects mismatched runtime/attempt identities.
3. Launch/cancel a job, including child processes, without privileged sidecar capabilities.
4. Crash the sidecar while the workload runs; verify the worker detects and reconciles both runtimes correctly.
5. Crash the worker mid-launch or mid-cancel; recover without automatic duplicate execution or invented success.
6. Enforce workload resource limits while keeping supervisor resource usage separately bounded.
7. Recreate the workload runtime while preserving declared project-owned durable storage.

## Supersession note

This ADR **supersedes the in-container-supervisor *placement recommendation* in ADR-0003**, not the broader ADR-0003 requirements for first-class jobs, attempt identity, cancellation, observation, and ambiguous-result handling. Keep ADR-0003 for its historical reasoning and link to this ADR instead of silently rewriting its original comparison.

## Later record

ADR-0006 records the launch path left open in this ADR. ADR-0007 records project storage. "Project-owned durable files or volumes" in the lifecycle section means that project-owned storage. It is not a commitment to Docker named volumes. ADR-0007 uses host-managed directories and restricted bind mounts first, and defers a named-volume adapter for `DATA` resources. A runtime stop still must not delete the `StorageResource`.

ADR-0012 narrows the V1 sidecar. It remains a separate protected container with no Docker socket and no writable directory shared with the workload. It holds the generation certificate and the supervisor session. It does not manage the job-control protocol and it does not keep an execution journal. Job launch, cancel, inspect, and log read stay on the launcher. Sidecar exit leaves the workload running. M4 does not restart the sidecar and does not start an environment stop for that exit. Start is complete when the workload is observed running.

ADR-0008 does not replace sidecar placement or broker privilege. The host-namespace process-control launch option stays deferred. Host-side `cgroup.kill` remains an emergency research path and is not the V1 launch or cancellation mechanism. Workload network membership, the exposure gateway, and firewall enforcement do not give the sidecar Docker, cgroup, or project-storage authority.

ADR-0014 supersedes the namespace-policy sentence above that gives environment CPU, memory, and process limits to runtime-managed cgroups alone, and it supersedes the earlier note that this hierarchy was not an approved supersession. systemd owns the parent slices. Docker owns the container scope under an authorized `CgroupParent`. The broker verifies the kernel files. The sidecar stays a separate protected container with no Docker socket and no writable cgroup. Its CPU, memory, and PID limits are charged to the control-plane budget, not to the workload pool. Per-job cgroups stay deferred. Job launch, cancel, inspect, and log read stay on the launcher, as ADR-0012 records. ADR-0014 does not put cancellation on the sidecar stream.
