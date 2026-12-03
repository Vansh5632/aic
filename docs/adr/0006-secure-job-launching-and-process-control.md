# ADR-0006 — Secure Job Launching and Process Control

- **Status:** Accepted as V1 architectural direction; implementation guarantees pending validation
- **Date:** 2026-11-23
- **Scope:** Single-node Linux/Docker execution engine
- **Related:** ADR-0001 (Environments and Jobs), ADR-0002 (Graceful Environment Shutdown), ADR-0003 (Job Execution and Process Supervision), ADR-0004 (Supervisor Communication), ADR-0005 (Protected Sidecar Supervision), ADR-0007 (Project Storage Ownership, Persistence, and Consistency), ADR-0008 (Networking, Exposure, and Resource Management)

## Context

The platform supports long-lived execution environments and first-class, managed jobs. Each environment uses a **protected supervisor sidecar** separate from an execution **workload container**. The sidecar initiates reverse gRPC to its assigned trusted host execution worker/broker, which alone owns privileged Docker/runtime operations.

We need to launch, inspect, cancel, and recover job attempts inside the workload container without granting the sidecar or the workload unrestricted Docker access. A long-lived environment may run repeated jobs over time; one managed job may be active per environment in V1. Cancelling a job must not necessarily destroy the environment.

The decision must balance the explicit owner-controlled-workload V1 threat model, process-supervision correctness, operational simplicity, and failure recovery. It must not claim strong isolation against deliberately malicious root-level code in the same workload container.

## Decision

**Use a minimal, restricted workload-side launcher as the container's effective PID 1, controlled through a broker-owned Docker Attach connection to the launcher's standard streams.** This is the selected **V1 implementation direction**, with specified critical verification gates. The protected sidecar and trusted broker remain separate components.

The design is:

```text
Control Plane (admission, desired state, durable records)
       |
Trusted Host Execution Worker / Broker (exclusive Docker authority)
       |\
       | \-- authenticated reverse gRPC <--- Protected Supervisor Sidecar
       |
       \---- Docker Engine Attach (private broker-owned session)
                   |
          Workload Container
             Launcher (effective PID 1)
                   |
              Managed Job
                   \-- Child Processes
```

The launcher accepts only a narrow, versioned command protocol: `HELLO`, `LAUNCH`, `INSPECT`, `CANCEL`, and shutdown coordination. The broker validates environment ownership, runtime generation, job admission, and execution attempt identity **before forwarding launch commands**. The launcher must not accept arbitrary Docker commands, host namespace operations, or arbitrary control clients.

This decision **does not** mean Docker Attach itself provides authorization, replay, durable execution results, exactly-once execution, or reliable whole-process-tree cancellation.

## Alternatives evaluated

| Alternative | Decision | Reason |
| --- | --- | --- |
| Direct broker-managed Docker Exec for each job | Not primary; retain as baseline experiment | Simplest command execution, but needs extra machinery for job scope ownership, cancellation, durable status, and reconnect |
| Minimal workload launcher + Docker Attach | **Chosen for V1** | Existing Docker attach/reattach support, no general workload-visible listener, explicit process supervision, moderate implementation complexity |
| Minimal launcher + filesystem Unix socket or TCP listener inside workload | Not chosen for V1 | Control endpoint visibility and authorization risk; additional mount/network policies |
| Broker-established private host-to-container descriptor channel | Contingency | Potentially useful security boundary but no general-purpose Docker create-time host FD injection mechanism; bootstrap/reconnect complexity |
| Host broker directly entering namespaces / managing processes | Deferred | Enlarges privileged trusted computing base and requires complex namespace, credential, and PID/cgroup handling |

## Launch and supervision contract

1. The control plane durably records an accepted job and its unique execution attempt before a side-effecting launch request is dispatched.
2. The broker resolves the runtime from trusted metadata. It rejects stale runtime generations, stopped admission, and conflicting operations. ADR-0007 additionally requires a matching mount inspection before job admission. ADR-0008 additionally requires verified network membership, firewall policy, resource enforcement, and a current capacity allocation before job admission. This ADR does not define storage, network, or admission ownership. Accepting this launch direction is not evidence that the validation gates in ADR-0007 or ADR-0008 have passed.
3. The broker connects (or reconnects) to the launcher through Docker Attach and establishes a versioned control session with a broker-owned epoch.
4. A `LAUNCH` request identifies `environment_id`, `runtime_generation`, `job_id`, `attempt_id`, and `request_id`, together with a validated command specification.
5. The launcher atomically reserves the single active job slot and deduplicates repeated requests for an existing attempt as far as its available execution evidence permits.
6. The launcher creates the job under a restricted execution identity, isolates control file descriptors, tracks the direct child, and supervises a distinct process group.
7. `ACCEPTED`, `STARTED`, and `EXITED` are separate events. `ACCEPTED` does not prove that `execve()` succeeded, and `STARTED` does not prove that a job will complete successfully.
8. Terminal job outcomes are committed based on observed evidence. Once committed, they are immutable under ordinary reconciliation.

**No automatic replay after ambiguous launch.** If a crash leaves uncertainty whether the command ran, do not launch it again merely because an acknowledgment was lost. Reconcile from available attempt evidence; use `LOST` if an authoritative outcome cannot be established.

## Docker transport and bootstrap

- The broker supplies a compatible platform-built launcher as a read-only mounted artifact, subject to supported-image/architecture constraints.
- The broker configures the launcher as the effective container entrypoint and keeps the runtime independent of any user shell session.
- First prototype configuration: `OpenStdin=true`, `StdinOnce=false`, `Tty=false`, and appropriate stdin/stdout/stderr attachment settings. These settings **must be checked experimentally** against the Docker Engine version in use.
- Transport is `POST /containers/{id}/attach?stream=1&stdin=1&stdout=1&stderr=1&logs=0` through the trusted Docker client.
- Without TTY, the broker decodes Docker's stdout/stderr multiplex frames; inside stdout, the launcher uses a bounded length-prefixed application protocol.
- Launcher stdout is reserved for protocol responses and events; stderr is diagnostic-only. Job output is captured into a separate bounded/replayable log mechanism, not forwarded raw into the launcher control stream.
- **No credentials or confidential command secrets are written into protocol stdout/stderr** because Docker's log handling and other daemon-authorized attachments may expose them.
- The broker enforces single active writer ownership and session fencing. Docker allows multiple attachments; this is an application-level safety property, not one guaranteed by Attach.
- No generic workload-visible TCP listener or filesystem socket is exposed as a management API.

Reconnection to container stdio is **supported by Docker at the attach API level**, but retaining stdin usability, handling disconnect-induced EOF, output backpressure, and control-session ownership are implementation hypotheses to test.

## Process identity and permissions

- Store stable logical identities: environment ID, runtime generation, job ID, attempt ID, launcher instance ID, and control-session epoch.
- The launcher owns kernel process handles while alive; use pidfds where supported to avoid numeric-PID reuse for leader signaling/inspection.
- A pidfd to one process does **not** represent an entire process tree. Jobs are launched into a separate process group; process-group signaling is a V1 best-effort cancellation mechanism, not hostile-process containment.
- Launcher and job execution credentials must be separated where supported. Job children drop unnecessary privileges/capabilities, inherit no control descriptors, and do not receive broker/sidecar credentials.
- Close control FDs in forked children, not only with `FD_CLOEXEC`; validate `/proc` visibility, ptrace permissions, and alternate access paths.
- Workload and sidecar never receive unrestricted Docker socket access or host cgroup management authority.

## Resource and cancellation policy

- Docker/container runtime manages the environment container scope's CPU, memory, and PID limits via host cgroups. ADR-0014 supersedes this sentence as a description of the whole hierarchy: systemd owns the parent slices, and the broker verifies the kernel result. The sentence remains true for the Docker-owned scope.
- Per-job cgroups are **not** a V1 dependency; evaluate broker-controlled per-job cgroup containment separately if process-group behavior proves insufficient.
- For cancellation, validate the attempt identity, send `SIGTERM` to the tracked process group, wait through the configured grace period, then escalate to `SIGKILL` if required. The duration is the daemon configuration recorded in ADR-0002. Delivery of the signal is not the observation that the attempt has ended.
- Observe process exit and evidence of tracked scope cleanup before declaring `CANCELED`.
- If descendants escape the supported process group, mark cancellation/cleanup incomplete and block new jobs; if stopping/recreating the environment, the broker may terminate the whole workload runtime.
- Do not promise application-level data consistency after forced termination.

## Recovery and evidence

- Broker disconnect must not by itself terminate a running job. Launcher keeps its existing process ownership while the runtime remains alive.
- On reconnect, the broker inspects the existing attempt and reconciles durable control-plane records with launcher evidence.
- Use a bounded execution journal/evidence store with clearly defined persistence and replay guarantees; it must not rely solely on an attached client remaining connected. Where journal writes can be interrupted around fork/exec, preserve ambiguity rather than claiming exactly-once execution.
- A launcher/PID 1 failure is a workload runtime failure, requiring external reconciliation.
- A container failure or host reboot terminates runtime processes; durable project storage remains separate.
- Docker daemon restart, attach channel EOF, stream backpressure, and journal durability are explicit validation targets, not assumed guarantees.

## Threat model and limits

The initial scope is single-node, owner-controlled development workloads. The architecture reduces accidental privilege exposure, but **does not constitute proven isolation against arbitrary hostile code** running inside the workload container. A compromised launcher or sufficiently privileged workload code can invalidate assumptions. The sidecar is not a route to host Docker privileges.

## Implementation verification gates

Acceptance of this ADR authorizes implementing the chosen V1 design and testing it. It does **not** authorize claiming unmeasured guarantees. Before relying on this channel in the stable execution engine, verify:

1. **Bootstrap:** Launcher starts correctly as PID 1 in each supported image/architecture and remains operational independently of attached clients.
2. **Detach/reattach:** Broker crash and new Docker Attach session leave a job running and allow later `INSPECT` and `CANCEL` without restarting the runtime.
3. **Input lifetime:** `OpenStdin`, `StdinOnce`, EOF and competing attachments behave safely across disconnects.
4. **Deduplication:** Lost acknowledgment plus repeated same `attempt_id` never knowingly launches a second copy while the runtime is healthy.
5. **Crash windows:** Fault injection around durable-intent write, spawn, exec, start acknowledgment, completion record, and worker restart preserves explicit `LOST` semantics for ambiguous outcomes.
6. **Cancellation:** Termination of ordinary child trees and resistance/escape cases is observed correctly; no false confirmation on incomplete cleanup.
7. **Channel isolation:** Unprivileged workload processes cannot inject framed commands, acquire control FDs, read restricted runtime state, or impersonate the broker under the supported threat model.
8. **Backpressure:** Large job logs or disconnected consumers cannot grow queues unboundedly or indefinitely block cancellation.
9. **Daemon/runtime failures:** Docker restart and launcher exit lead to conservative reconciliation, not duplicate execution or an invented `STOPPED` result.

If any **security, reconnection, or correctness** gate cannot be satisfied, **reopen ADR-0006 and revise the broker-to-launcher transport**. Preserve the protected sidecar, trusted broker, and restricted-launcher architectural boundaries unless evidence requires changing them.

## Consequences

**Advantages**
- Reuses Docker's documented attach/reattach transport rather than implementing custom host namespace entry.
- Keeps privileged runtime authority at the trusted worker/broker.
- Supports an explicit long-lived process owner for managed job identity and cancellation.
- Avoids a generally addressable launcher management server inside the workload.

**Costs / risks**
- Container entrypoint replacement and supported-image compatibility constraints.
- Docker-specific stdio framing and connection-lifetime behavior.
- Control frames may enter Docker log infrastructure; secrets must be excluded.
- Shared-container process security requires testing; PID/UID boundaries alone do not provide hostile-code containment.
- Additional execution journal, idempotency and reconciliation engineering.
- Process groups cannot guarantee cleanup of deliberate escapees; stronger containment may be needed later.

## Later record

ADR-0008 refines resource enforcement and admission. It does not change the launcher or the Docker Attach decision, and it does not pass the verification gates in this ADR. Per-job cgroups remain outside V1. The rule against a launcher management listener still forbids a workload TCP or filesystem control API. The host exposure gateway is a separate unprivileged process and is not that API. If an Attach security or correctness gate fails, this ADR is still the record to reopen.

ADR-0014 supersedes the hierarchy conflict that the previous paragraph left unresolved. systemd owns the parent slices. Docker owns the container scope under an authorized `CgroupParent`. The broker reads the kernel files before job admission. Full memory and PID limits are reserved before create. When the launcher `Cancel` cannot finish, including when the PID budget is full, the broker stops that generation's workload container with the Docker stop API. That fallback does not use `docker exec`, does not use `cgroup.kill`, and does not move `Cancel` onto the sidecar stream. A successful launcher cancel leaves the container and its reservation in place.

## References

- Docker Engine API — Attach to a container: https://docs.docker.com/reference/api/engine/version/v1.57/operations/ContainerAttach/
- Docker Engine API — Create a container: https://docs.docker.com/reference/api/engine/version/v1.57/operations/ContainerCreate/
- Docker Engine API — Create exec instance: https://docs.docker.com/reference/api/engine/version/v1.57/operations/ContainerExec/
- Linux kernel — cgroup v2: https://www.kernel.org/doc/html/latest/admin-guide/cgroup-v2.html
- Linux man-pages — pidfd_send_signal(2): https://man7.org/linux/man-pages/man2/pidfd_send_signal.2.html
