# ADR-0012: Sidecar Control Presence

- **Status:** Accepted for the M4 decisions it records. Implemented in this tree. `docs/qualification/m4-2026-12-02.md` records a clean-tree pass at f155024 and closes M4.
- **Date:** 2026-12-02
- **Scope:** What the V1 sidecar holds, how its certificate is issued, and how startup, admission, and sidecar failure behave
- **Related:** ADR-0004 (Supervisor Communication), ADR-0005 (Protected Sidecar Supervision), ADR-0006 (Secure Job Launching and Process Control), ADR-0008 (Networking, Service Exposure, and Resource Management), ADR-0010 (Launcher Protocol v1), ADR-0011 (Lifecycle, Journal, and Crash Recovery), FR-19, FR-20, FR-21, FR-22, FR-23, FR-24, FR-28, FR-29

## Context

M3 runs an environment as one workload container. `aicd` attaches to `aic-launcher` and submits, inspects, cancels, and reads logs through that session. The operation journal in SQLite is the durable record of intent and outcome. The workload uses Docker's `none` network.

The roadmap blocks M4 on two decisions. ADR-0005 assigns the sidecar the job-control protocol, execution evidence, and a local journal. ADR-0006, which M3 implemented, assigns process ownership and the execution record to the launcher. The sidecar is specified to have its own PID namespace, no Docker socket, and no writable directory shared with the workload, so it cannot see the job. ADR-0004 leaves certificate issuance open and places job commands on the reverse gRPC stream. ADR-0011 names supervisor execution records as a recovery source where the supervisor holds that evidence.

`sessions` already stores the launcher epoch. Launcher hello advances that epoch and sends it on the Attach channel.

## Alternatives considered

1. **The sidecar owns job control.** Start, cancel, and inspect move onto the reverse gRPC stream. This reopens the launcher path. The sidecar cannot observe the process it would be asked to run.
2. **The sidecar stores a copy of launcher observations.** Recovery could read that copy after the launcher is gone. The sidecar would still be unable to produce the observation itself. The broker journal and the launcher already hold the evidence M3 uses.
3. **One shared epoch.** A new supervisor session would also advance the launcher epoch and could fence a running job.
4. **A disconnected supervisor blocks every control action, including cancel and log read.**
5. **Sidecar exit restarts the sidecar, or starts the environment stop path.**
6. **The sidecar generates its own key, or certificates rotate while a generation is running.** The sidecar still does not generate its own key. The lifetime flag is recorded below. In-place renewal of a generation certificate is recorded in ADR-0017.
7. **Start stays in progress until the sidecar has registered.**
8. **The sidecar is a control presence.** It registers, authenticates, and holds a supervisor session. Job control stays on the launcher. The sidecar keeps no execution journal.

## Decision

Choose **Option 8**, with the session, admission, certificate, startup, and liveness rules below.

This narrows ADR-0005 for V1. The sidecar remains a separate protected container with no Docker socket and no shared writable directory with the workload. It does not manage the job-control protocol, and it does not keep execution evidence or a local journal.

This narrows ADR-0004 for V1. The sidecar still dials an authenticated, encrypted, long-lived reverse gRPC stream. Mutual TLS is required for that stream. The stream carries registration and session fencing. Job launch, cancel, inspect, and log read stay on the launcher channel from ADR-0006 and ADR-0010. Reconnection does not reconcile a sidecar journal.

This narrows ADR-0011 for V1. Supervisor execution records are not an applicable `LOST` source. Recovery does not wait on a sidecar journal. The applicable sources are the operation journal, runtime inspection, launcher execution records, persisted exit and termination evidence, and the runtime generation and attempt identity.

### Two containers

A running generation has a workload container and a sidecar container. The workload runs the launcher and the job. The sidecar dials `aicd` and holds the control session for that generation.

Start creates and starts both containers. Start is complete when the workload is observed running. Supervisor connectivity is a separate fact. It does not change the environment's observed state.

Stop, start, and recreate move both containers. Stop keeps the ADR-0002 order: the active job is canceled through the launcher, and both containers are stopped after that termination is observed or the cancellation is escalated. A disconnected sidecar does not block that stop. Recreate keeps the environment ID, allocates a new runtime generation, and issues a new sidecar certificate for that generation.

Creating the pair follows the existing order: commit intent, perform the external effect, inspect the result, and reconcile after a crash. A missing observation is not proof that a container was not created.

### Supervisor session

Registration carries `environment_id`, `runtime_instance_id`, `runtime_generation`, `supervisor_instance_id`, and a protocol version. Those values are claims. They are not credentials.

The daemon accepts a registration only when the client certificate authenticates the peer and the claimed generation is the stored generation for that runtime. A peer that presents copied identifiers and no valid certificate for that generation is rejected. A certificate issued for one generation does not authenticate another generation.

On acceptance the daemon assigns a session identity and a durable, monotonic supervisor epoch for that runtime instance. One runtime instance has one authoritative supervisor session. A valid new session supersedes the older epoch. Commands and reports from the older epoch are rejected and do not change job or environment state.

The launcher epoch remains the epoch M3 stores and sends on hello. Supervisor registration does not advance it. A new supervisor session leaves the launcher epoch in place, so a running job stays controllable through the launcher while the supervisor is disconnected.

Loss of the stream is the disconnect observation. This decision sets no heartbeat interval and no reconnect backoff.

### Admission

`aicd` admits jobs. The sidecar does not.

A new job is accepted only while the current runtime has a connected supervisor session. Cancel, inspect, and log read stay on the launcher, including while the supervisor is disconnected. Disconnect does not fail a running job and does not authorize a second attempt.

A registration that supersedes the old session opens admission for a new job again.

### Certificate issuance

`aicd` holds a local certificate authority on the host, outside every container. Before the sidecar starts, `aicd` generates that sidecar's key and a certificate bound to the runtime generation, and bind-mounts them into the sidecar only.

The workload does not receive that material through a mount, an environment variable, process inspection, logs, or any other platform path. The sidecar does not receive the Docker socket.

A generation certificate is renewed in place under ADR-0017. The next generation still receives its own certificate. Authority rotation stays outside this decision. The key type, the lifetime flag, and the file layout are recorded below.

### Sidecar failure

If the sidecar exits and the workload is still running, the workload stays running. Supervisor connectivity is disconnected. The job stays as it is. New jobs stay blocked.

M4 does not restart the sidecar and does not start an environment stop because the sidecar exited. The operator gets a sidecar back by stop, start, or recreate.

### Control network

The sidecar joins a platform-owned Docker network. That network is not a project `NetworkResource`. The broker endpoint for the reverse gRPC stream is on that network. The workload stays on Docker `none`.

Firewall denial of sidecar-to-sidecar traffic, internet access, and workload access to the control network stays with M7. Subnet size stays the open ADR-0008 hypothesis. This decision does not choose a prefix length.

## Implementation choices

The daemon refuses to start when any of these flags is missing. None of them has a default. The lab scripts pass the values named here. Those values are experimental. They are not platform defaults.

| Flag | Meaning | Lab script value |
| --- | --- | --- |
| `--sidecar` | Host path of the static `aic-sidecar` binary | the built binary |
| `--sidecar-image` | Local image the sidecar container runs. The platform does not pull it. | `debian:bookworm-slim` |
| `--sidecar-cpu-millis` | Sidecar CPU limit, a positive integer | `100` |
| `--sidecar-memory-bytes` | Sidecar memory limit, a positive integer | `67108864` |
| `--sidecar-pids` | Sidecar PID limit, a positive integer | `64` |
| `--sidecar-redial` | Delay before the sidecar dials again after the stream ends | `1s` |
| `--sidecar-cert-lifetime` | Validity of a generation certificate, a positive duration | `24h` |
| `--sidecar-cert-renew-before` | How early ADR-0017 starts renewal, a positive duration shorter than the lifetime | `1h` |
| `--control-port` | TCP port of the broker endpoint on the control network | `7443` |
| `--ca-dir` | Host directory for the authority and the per-runtime keys | a host path outside every container |

The static `aic-sidecar` binary is bind-mounted read-only at `/aic-sidecar`. The certificate directory for that runtime is bind-mounted read-only at `/run/aic-sidecar`. The sidecar container's entrypoint is `/aic-sidecar`.

Keys are ECDSA P-256. The authority lives in `--ca-dir` as `ca.crt` and `ca.key`. The authority certificate and the broker endpoint certificate are valid for 10 years from issuance. That duration is not a generation-certificate lifetime and is not a daemon flag. The broker endpoint certificate is reissued when the control-network gateway address changes. The broker endpoint certificate is `server.crt` and `server.key` in that same directory. Each runtime generation gets `<ca-dir>/runtimes/<runtime_instance_id>/client.crt`, `client.key`, and a copy of `ca.crt`. Key files are mode `0600`. The sidecar drops every capability, including the override that would let root read another user's key, so the container process runs as the numeric uid and gid that own that certificate directory. When the Docker daemon remaps user namespaces, that host uid is outside the subordinate range, and a remapped process cannot read the key. The sidecar container then uses the host user namespace so the process uid stays the directory owner. The workload container stays in the daemon's user namespace. The client certificate's URI SAN is `aic://runtime/<runtime_instance_id>/generation/<generation>`.

Each file is written to a temporary name, synced, renamed, and its directory is synced. The key is written before its certificate, so a newly created certificate never lacks its key. An interrupted replacement can leave a new key beside the old certificate, and that counts as a mismatch. After a power cut a damaged or mismatched broker endpoint pair is issued again. A damaged authority is not: a new one would cut off every running sidecar, so `aicd` refuses to start and names the files to restore. A missing `ca.crt` creates a new authority only when nothing was issued from that directory.

The control network is the Docker network named `aic-control`, labeled `aic.network=control`. Docker chooses its subnet. The broker endpoint listens on that network's gateway address and `--control-port`.

Container labels keep the M3 keys and add `aic.role`. The workload value is `workload`. The sidecar value is `sidecar`. A container from before this label is reconciled as the workload.

`supervisor_sessions` stores one row per runtime instance: `session_id`, `epoch`, `supervisor_instance_id`, `connected`, and `updated_at`. `epoch` is at least 1. A trigger rejects an epoch that decreases. `runtime_instances` gains `sidecar_container_id`, `sidecar_cert_serial`, and `sidecar_cert_not_after`. The existing `sessions` table remains the launcher epoch.

The schema source is `proto/supervisor/v1/supervisor.proto`. `Supervisor.Connect` is one bidirectional stream. `SidecarMessage.register` is field 1 and `SidecarMessage.report` is field 2. `Register` fields are `environment_id` 1, `runtime_instance_id` 2, `runtime_generation` 3, `supervisor_instance_id` 4, `protocol_version` 5. `DaemonMessage.register_reply` is field 1, `superseded` is field 2, and `error` is field 3. `RegisterReply.session_id` is field 1 and `RegisterReply.epoch` is field 2. `Report.epoch` is field 1. `Error.code` is field 1. `ERROR_CODE_STALE_SESSION` is 1 and `ERROR_CODE_REJECTED` is 2. On `Environment`, `supervisor_connected` is field 13 and `supervisor_epoch` is field 14.

A submit against an environment observed `RUNNING` is rejected while the supervisor session is disconnected or the generation certificate is expired. A submit while the environment is `STOPPED`, `ABSENT`, `CREATING`, or `STARTING` keeps the M3 rule and leaves the job `PENDING`. Launch waits until that runtime has a connected supervisor session and a certificate whose `not_after` is still ahead. Cancel, inspect, and log read do not wait on that session.

`aicd` marks every supervisor session disconnected when it starts. The sidecar redials after `--sidecar-redial` when the stream ends or the daemon sends `Superseded`. Each accepted registration stores a higher epoch. The sidecar process draws its `supervisor_instance_id` once and keeps it across redials.

The reconcile loop creates the workload, issues the certificate, creates the sidecar, then starts the workload and the sidecar. Observed `RUNNING` follows the workload. A sidecar that has exited on a running environment is left exited. Stop and remove act on both containers. An absent sidecar does not block stop. Remove deletes that runtime's certificate directory. Failpoints are `after_sidecar_cert` and `after_sidecar_create`.

## What this ADR does not decide

- Heartbeat timing on the launcher channel.
- Authority rotation. In-place renewal of a generation certificate is recorded in ADR-0017. ADR-0015 records that a restored installation rejects old sidecar certificates.
- Terminal sessions.
- Log retention after the launcher exits.
- The nftables rules for the control network, and the control network's prefix length.

## Qualification

M4 is not closed by this ADR. The clean-tree pass is recorded in `docs/qualification/m4-2026-12-02.md`. The checks for that run are:

- Kill the sidecar. The workload keeps running. Status shows the supervisor disconnected and the workload running. The job is unchanged. No replacement sidecar appears, and the environment stop path does not start.
- Submit a new job while the supervisor is disconnected. The submit is rejected. Cancel, inspect, and log read for the running job still reach the launcher.
- Accept a new supervisor session. Its epoch is higher. Reports from the older epoch are rejected. The launcher epoch is unchanged. A new job can be submitted again.
- Present copied identifiers with no certificate for that generation. The registration is rejected.
- Search the workload filesystem, environment, and process list for the sidecar key and certificate. They are absent.
- Start an environment. Start completes when the workload is running, including before the sidecar has registered. A new job waits until registration succeeds.
- Recreate the environment. The environment ID is unchanged, the generation is new, and the previous generation's certificate does not authenticate the new sidecar.
- A generation certificate past its `not_after` rejects a new job while the supervisor stream stays connected. A new dial with that certificate is not accepted. After a successful renewal under ADR-0017, the stored certificate is the new one, and that check does not describe the renewed generation.
