# ADR-0017: Sidecar Certificate Renewal

- **Status:** Accepted, 2026-12-29. No qualification run is recorded.
- **Date:** 2026-12-29
- **Scope:** In-place renewal of a runtime generation's sidecar certificate, the journal order for that write, and the daemon flag that starts it
- **Related:** ADR-0004 (Supervisor Communication), ADR-0011 (Lifecycle, Journal, and Crash Recovery), ADR-0012 (Sidecar Control Presence), ADR-0015 (Whole-Platform Backup and Offline Restore), FR-13, FR-20, FR-21, FR-22, FR-23, FR-28, FR-29, FR-65, FR-108

## How to read this record

| Kind | Meaning |
| --- | --- |
| Approved decision | Accepted by the owner on 2026-12-29. Implementation follows it. |
| Specification choice | Required to make an approved decision executable against the current code. A review can reject the choice without reopening in-place renewal. |

Decision D3 in the 2026-12-28 design is the approved direction: `aicd` reissues the sidecar certificate in place before it expires. The generation does not change. This record settles the journal, crash, admission, and flag rules that D3 left open.

## Context

ADR-0012 issues one certificate per runtime generation. `internal/supervisor/ca.go` `Issue` writes the key, then the certificate, each through a synced rename. `internal/journal/sidecar.go` `ensureSidecar` stores `sidecar_cert_serial` and `sidecar_cert_not_after` after that write. `RegisterSupervisor` accepts a registration only when the presented serial equals the stored serial and `sidecar_cert_not_after` is still ahead. A submit or a launch against a running environment is refused while that stored time has passed. The M4 record shows that an already-open supervisor stream stays connected after expiry, and that a new dial with the expired certificate is refused.

When the certificate expires, the generation cannot admit a new job. The operator recreates the environment. Recreate allocates a new generation, a new runtime identity, and a new certificate. The workload is interrupted for a certificate.

The sidecar process loads the certificate directory on every dial. `cmd/aic-sidecar/main.go` `hold` calls `supervisor.LoadClientTLS` at the start of each attempt. The broker bind-mounts that runtime directory read-only at `/run/aic-sidecar`. A host rename of `client.key` or `client.crt` is visible on the next open. The live TLS session does not re-read the files.

`Issue` always writes a new pair. After a crash between the first issue and the database update, `ensureSidecar` sees an empty serial and calls `Issue` again. That path is first issuance. Renewal cannot reuse it: a stored serial is already present, so `ensureSidecar` returns without reading the files.

The first issuance is not an operation row today. Renewal is a later filesystem effect on a live generation, so it follows the ADR-0007 and ADR-0011 order.

## Sentences this record supersedes

ADR-0012 stays in force except for these sentences. The matching ADR-0012 edit lands with this implementation.

From **Certificate issuance**:

> A generation is not renewed in place. The next certificate arrives with the next generation. Renewal while a generation is running and rotation of the authority stay outside this decision.

Replacement: a generation certificate is renewed in place under this ADR. The next generation still receives its own certificate. Authority rotation stays outside both records.

From **Alternatives considered**, item 6, only the renewal half:

> The sidecar generates its own key, or certificates rotate while a generation is running. Rotation needs a lifetime and a renewal protocol. Neither is decided.

The sidecar still does not generate its own key. The lifetime flag is already recorded in ADR-0012. The renewal protocol is this ADR.

From **What this ADR does not decide**:

> Certificate renewal within a generation, authority rotation, and the backup rule that a restored installation rejects old sidecar certificates.

Renewal within a generation is decided here. Authority rotation stays open. ADR-0015 already records that a restored installation rejects old sidecar certificates.

From **Qualification**, the last M4 check stays true for a certificate that is still the stored certificate and is past its `not_after`. After a successful renewal, the stored certificate is the new one, and that check does not describe the renewed generation.

These ADR-0012 sentences stay:

- One host-issued certificate authenticates one runtime generation. A certificate issued for one generation does not authenticate another.
- The workload does not receive the sidecar key or certificate.
- Registration claims are not credentials. The daemon accepts a registration only when the client certificate authenticates the peer and the claimed generation is the stored generation.
- A new job is accepted only while the current runtime has a connected supervisor session. Disconnect does not fail a running job and does not authorize a second attempt.
- The key is written before its certificate. An interrupted replacement can leave a new key beside the old certificate, and that counts as a mismatch.

## Alternatives considered

1. **Recreate the environment when the certificate is near expiry.** The generation changes, the workload stops, and a running job is cancelled. D3 rejected this.
2. **The sidecar generates a new key and asks for a signature.** The sidecar would hold a second protocol and a second private-key path. ADR-0012 already rejected sidecar-generated keys.
3. **Renew by writing the new serial to SQLite first, then the files.** A crash would leave the database naming a serial the files do not hold. The sidecar could not register, and recovery would have to invent the missing pair.
4. **Keep the old certificate files until the new serial is stored, then swap.** The sidecar could still load the old pair after the database moved, or load a mixed pair. Two live identities would exist for one generation.
5. **Drop the live supervisor stream when the files change.** Admission would close on every renewal. FR-28 and FR-29 do not require that. The open stream was already authenticated.
6. **Reissue in place, keep the generation, journal the write, and adopt a complete on-disk pair after a crash.**

## Decision

Choose **Option 6**.

`aicd` renews the certificate of a live runtime generation before it expires, and also after it has already expired. The runtime identity, the generation, the workload container, and the sidecar container stay the same. The sidecar binary does not change.

Renewal is safe on this tree because all of the following hold. If a later change breaks one of them, in-place renewal stops until this record is revised.

- The certificate directory is bind-mounted, not the individual files. `internal/broker/control.go` mounts `spec.CertDir` at `/run/aic-sidecar`.
- Each file is replaced by synced rename, key first, as ADR-0012 already requires.
- Registration still requires the stored serial. TLS verification of the CA signature is not enough.
- The live stream is left open. A redial during the write fails closed and retries after `--sidecar-redial`.

### When renewal runs

On each reconcile pass, after the maintenance barrier check, `aicd` inspects each environment's latest runtime.

Renewal starts when all of these are true:

- The sidecar is configured.
- The runtime has a stored sidecar serial and a stored `not_after`.
- The environment's desired state is not `DELETED`.
- The runtime is not being removed.
- The stored `not_after` is at most `--sidecar-cert-renew-before` ahead of the daemon clock, or is already past.

Specification choice: a stopped environment whose runtime still holds that certificate is included. Start does not call `Issue` when a serial is already stored. A certificate that expires while the environment is stopped would otherwise stay expired, the sidecar could not dial after start, and the operator would have to recreate. Renewal while stopped writes the files with no sidecar process reading them.

A runtime that has no stored serial is first issuance. `ensureSidecar` keeps that path. Renewal does not run for it.

An environment observed `UNKNOWN` is left alone until inspection recovers. Renewal does not guess.

### Operation type and fields

No migration is required. `runtime_instances.sidecar_cert_serial` and `sidecar_cert_not_after` already hold the current identity. `SetSidecarCertificate` already updates both. The operations table already stores type, target, fingerprint, payload, and state.

The operation type is `SIDECAR_CERT_RENEW`.

| Field | Value |
| --- | --- |
| Scope | `PROJECT`, scope id = the environment's project |
| Target | runtime instance id |
| Idempotency key | `sidecar-cert-renew:<runtime_id>:<serial being replaced>` |
| `OperationRequest.operation_type` | `SIDECAR_CERT_RENEW` |
| `OperationRequest.target_id` | runtime instance id |
| `OperationRequest.environment_id` | environment id |
| `OperationRequest.project_id` | project id |
| `OperationRequest.expected_generation` | runtime generation |
| `OperationRequest` field 45 | `sidecar_cert_serial`, the serial being replaced |

Field 45 is reserved for this lane. Fields 34 through 43 stay unused. Field 44 remains `restore_export_id`. The fingerprint is SHA-256 over the deterministic encoding of that message, as ADR-0011 already requires.

A later renewal of the same runtime uses the new stored serial, so it is a new key and a new fingerprint. An unfinished renewal of the same serial reuses the existing operation.

The payload stores the same `OperationRequest`. Recovery reads the runtime id, the generation, and the serial being replaced from that payload. It does not invent them.

This operation is not a client request. `aic` gains no renewal command.

### Durable order

No database transaction stays open across the file writes.

1. Commit the operation as `PENDING`, then authorize it to `EXECUTING`.
2. Read the certificate directory. If the on-disk pair is adoptable under the rules below, skip the write.
3. Otherwise write the new key, then the new certificate, then refresh the copy of `ca.crt`. Each file uses the existing synced rename. The generation URI stays `aic://runtime/<runtime_instance_id>/generation/<generation>`.
4. Read the files back. The pair must be adoptable, and its serial must not be the serial being replaced, unless step 2 adopted that same pair because the database already stored it.
5. Update `sidecar_cert_serial` and `sidecar_cert_not_after` from the pair on disk.
6. Record the observation. The operation becomes `SUCCEEDED`.

Failpoints for the crash windows are `after_sidecar_renew_intent`, `after_sidecar_renew_key`, `after_sidecar_renew_cert`, and `after_sidecar_renew_db`. `after_sidecar_cert` remains the first-issuance failpoint.

### Crash at each boundary

A missing observation is not proof that the write did not happen. Recovery inspects the files and the stored serial. It does not call `Issue` merely because the daemon restarted.

| Crash after | On disk | Database | Recovery |
| --- | --- | --- | --- |
| Intent, before the key write | Old pair, serial matches the stored serial | Old serial | The pair is not a new identity. Issue a new pair, then continue. |
| Key write, before the certificate write | New key beside the old certificate | Old serial | The pair does not match. `LoadClientTLS` fails. Issue a new pair. |
| Certificate write, before the database update | New matching pair, signed by this CA, same runtime and generation | Old serial | Adopt the on-disk serial and `not_after`. Do not issue a third pair. |
| Database update, before the observation | New matching pair | New serial | The stored serial matches the files. Record `SUCCEEDED`. |
| Observation | New matching pair | New serial | The operation is already terminal. Leave it. |

If the files are missing, signed by another CA, or name another runtime or generation, recovery issues a new pair for this runtime and generation. It does not adopt. A permission error while reading the files leaves the operation unfinished. That error is not treated as proof that the pair is unusable.

If `Issue` returns an error, the operation stays `EXECUTING` or becomes `UNCERTAIN`. The next pass inspects again. A write error is not a definitive failure of the generation. The environment is not marked `ERROR`, and recreate is not started.

### The window with a new key beside the old certificate

`Issue` writes `client.key` first. Until `client.crt` is renamed, the directory holds a new key and the old certificate. That pair does not load.

If the sidecar dials in that window, `hold` calls `LoadClientTLS`, the load fails, and no registration is sent. The sidecar waits `--sidecar-redial` and tries again. The design sentence that the claim is rejected is true only after both files are the new pair. In the key-only window there is no claim.

The live stream, if it is still open, stays open. It already holds the old certificate in memory. Job admission continues while that session stays connected and the stored `not_after` is still ahead.

### Adopting an on-disk pair

A pair is adopted only when every check passes:

1. `client.crt` and `client.key` both load, and the key belongs to the certificate.
2. The certificate's signature verifies against this daemon's CA certificate.
3. The URI SAN names this runtime instance id and this runtime generation.
4. The certificate is inside its validity interval on the daemon clock.

If the stored serial already equals the on-disk serial, the database update has already happened. Recovery records the observation.

If the stored serial is the serial being replaced, and the on-disk serial is different, recovery adopts the on-disk serial and `not_after`. That is the crash between the files and the database.

If the stored serial is the serial being replaced, and the on-disk serial is the same, the write has not produced a new identity. Recovery issues a new pair.

A pair that fails any check is not adopted.

### The old serial between the file write and the database update

Yes. The old serial can still register in that window.

`RegisterSupervisor` compares the presented serial with `runtime_instances.sidecar_cert_serial`. Until step 5 commits, that column still holds the old serial. TLS accepts any unexpired client certificate signed by this CA. A presenter of the old certificate therefore still passes both checks.

That is safe:

- The old certificate was the authorized identity of this generation until the database records the new serial.
- The sidecar's bind mount no longer holds the old pair after the certificate rename. The running sidecar redials with the files on disk. After both files are new, that redial presents the new serial, which does not match the stored serial, and the registration is rejected. The sidecar retries after `--sidecar-redial`.
- A copy of the old certificate could already register before renewal started. The window grants no new capability.
- After the database update, the old serial is rejected even if TLS still accepts an unexpired signature. The new serial is accepted.
- One runtime still has one authoritative session. A registration that succeeds in the window supersedes the previous epoch, as FR-22 already requires.

The live stream is not torn down when the files change. Renewal does not by itself disconnect the supervisor.

### Already expired

Renewal still runs. The stored `not_after` is in the past, so the window test is true.

Until the database update, a new job stays refused, which is the current rule. An open stream may still be connected. A new dial with the expired certificate fails TLS.

After the database update, the stored `not_after` is the new certificate's time. If the supervisor session is still connected, a new job can be admitted even before the sidecar redials. The session was already authenticated. If the session is disconnected, admission waits for a successful registration with the new serial.

### Stopped runtime

Covered above. The files are replaced. The sidecar is not running, so no dial occurs during the write. The next start starts the existing sidecar container. `hold` loads the new pair.

### Closed maintenance barrier

`Loop.Pass` returns before environment work when `DB.Closed` is true. That is a closed barrier or a pending restore. Renewal does not start, and an unfinished renewal does not continue, while the pass is skipped.

Backup already refuses an `EXECUTING` or `UNCERTAIN` operation other than the export's own. An unfinished renewal therefore blocks export until it finishes or is closed. If the runtime is no longer served, a `PENDING` renewal is withdrawn to `ABORTED`. An `EXECUTING` renewal becomes `UNCERTAIN`, because the files may or may not have been written, and then `FAILED`, because the operation will not be resumed. An `UNCERTAIN` renewal becomes `FAILED` for the same reason. Those are listed journal transitions. This ADR does not add a wait.

### Restored installation

The export does not contain the CA key, the sidecar keys, or the broker keys. Restore refuses a `--ca-dir` that already holds `ca.crt`. The first start of `aicd` opens an empty CA directory and creates a new authority. `FirstStart` retires restored runtimes. Environments observed `STOPPED` become `ABSENT`. A later start allocates a new generation and issues a first certificate through `ensureSidecar`.

Renewal does not run while restore is pending, because `Pass` sees `Closed`. Renewal does not adopt files from the source host: those files are not restored. An old sidecar certificate fails TLS against the new authority, which is the ADR-0015 fence. BR-07 stays the restore check. This ADR does not change restore.

A restored runtime row still carries the source serial and `not_after`. Observed `ABSENT` means that runtime has no container to serve. Renewal does not issue for it. After remove, the same `ABSENT` observation is what stops renewal. `container_id` is not cleared on remove, so that column is not the fact used here. During the removal window the environment is still `STOPPED`, so renewal also refuses desired `DELETED` and an open recreate. A stopped environment whose containers still exist stays `STOPPED` and is still renewed.

### Repeated issue failures

Each pass inspects the unfinished operation. If the new pair is not adoptable, `Issue` may run again. Each run writes a new serial. The database is not updated until an adoptable pair is on disk.

There is no retry limit and no new timeout. A compiled limit would be a number the operator did not set. The generation stays on the last stored serial until a write succeeds. If that stored certificate expires, new jobs stay refused until renewal succeeds or the operator recreates.

### Clock changes

Certificate validity, the stored `not_after`, and the renewal window all use wall clock. They do not use a monotonic clock.

- If the clock jumps forward, a certificate may enter the window or appear expired. Renewal starts. TLS uses the same host clock, so a new dial with an expired certificate still fails.
- If the clock jumps backward, the stored certificate appears valid for longer, and renewal is delayed. A newly issued certificate keeps the existing one-minute `NotBefore` slack.
- Tests that inject `Loop.Now` must compare the stored `not_after` with that same clock. `Issue` today calls `time.Now` directly. Specification choice: renewal decisions and the `not_after` written by a renewal use the daemon clock the loop already holds. First issuance may keep `time.Now` until that path is touched.

A clock jump does not by itself disconnect a live stream, fail a running job, or authorize a second attempt.

### Flag `--sidecar-cert-renew-before`

The flag is required when the sidecar is enabled. In this tree `aicd` already refuses to start unless the sidecar flags are set, so the new flag is required at every daemon start.

Rules:

- The flag must be present. There is no compiled default.
- The value must be a positive duration.
- The value must be shorter than `--sidecar-cert-lifetime`. An equal or longer window would make a newly issued certificate immediately eligible, and renewal would repeat without bound.
- The lab scripts pass `1h`. That value is a fixture. It is not a platform default. The binary has no default for this flag.

`internal/supervisor.Open` continues to require a positive lifetime. The renew-before check lives with the other daemon flag checks in `cmd/aicd`.

### Owner-visible admission

| Situation | New job | Running job | Workload |
| --- | --- | --- | --- |
| Renewal starts, stream stays connected, stored certificate not yet expired | Accepted | Unchanged | Unchanged |
| Sidecar redials while the key and certificate do not match | Refused while disconnected | Continues | Continues |
| Sidecar redials after both files are new and before the database update | Refused while disconnected | Continues | Continues |
| Database updated, sidecar not yet redialed, old stream still connected | Accepted | Unchanged | Unchanged |
| Stored certificate already expired, renewal not yet committed | Refused | Continues if it was already running | Continues |
| Renewal committed, session connected | Accepted | Unchanged | Unchanged |
| Renewal repeatedly fails and the stored certificate expires | Refused | Continues if it was already running | Continues |

Renewal does not occupy the managed-job slot. It does not cancel a job. It does not stop or recreate the environment. The workload container id does not change. FR-23 still holds: the new key and certificate stay in the sidecar's certificate directory.

### Out of scope

- Rotation of the certificate authority.
- Rotation of the broker endpoint certificate, except the existing reissue when the control-network gateway address changes.
- A sidecar protocol change, a sidecar restart, or a generation change.
- Journaling the first issuance. That path stays as ADR-0012 implemented it.
- Heartbeat timing and reconnect backoff. The sidecar already redials after `--sidecar-redial`.
- Backup encryption, and any restore that reuses the source authority.

## FR and gate IDs

| ID | What this record requires |
| --- | --- |
| FR-20 | The reverse stream stays mutually authenticated. Renewal keeps one current certificate identity per generation. |
| FR-21 | Registration still authenticates the provisioned identity and checks the generation. The serial check stays. |
| FR-22 | One authoritative session per runtime. Renewal does not invent a second session. A stale epoch still changes nothing. |
| FR-23 | The new material stays on the sidecar path. The workload does not receive it. |
| FR-13 | Renewal does not take the job slot and does not give the job a second allocation. |
| FR-28, FR-29 | Renewal, a failed redial, or a disconnect does not fail a running job and does not authorize a new attempt. |
| FR-65 | Restore still creates a new authority and rejects old sidecar certificates. Renewal does not run on restored physical state. |
| FR-108 | Intent, effect, observation, and reconciliation stay in that order. |

The M4 checks in `docs/qualification/m4-2026-12-02.md` remain the issuance and expiry evidence for a daemon that has not renewed. They are not evidence that renewal works.

The renewal gates are unrun until a file under `docs/qualification/` records them:

| Gate | Check |
| --- | --- |
| CR-01 | `aicd` refuses to start when `--sidecar-cert-renew-before` is missing, not positive, or not shorter than the lifetime. |
| CR-02 | With a short lifetime, a job runs across a renewal. The workload container id is unchanged. The stored serial changes. The generation is unchanged. |
| CR-03 | After the original `not_after`, a second job is accepted. |
| CR-04 | A crash at `after_sidecar_renew_cert` recovers. The on-disk pair is adopted or replaced. The sidecar registers. |
| CR-05 | After renewal, the previous certificate is refused on a new dial. |
| CR-06 | A closed maintenance barrier does not renew. After the barrier opens, a certificate inside the window is renewed. |

## Implementation choices

These are specification choices.

- `CertIssuer` gains a read of the on-disk pair. `internal/supervisor` stays the only package that parses those files. The journal does not open the CA key.
- `Loop.Pass` calls one renewal function. That function reconciles unfinished `SIDECAR_CERT_RENEW` operations, then starts renewal where the window test is true.
- `ensureSidecar` still issues only when the stored serial is empty.
- `cmd/aic-sidecar` is unchanged.
- `internal/admission.RegisterSupervisor` is unchanged. The serial check is the fence.
- The sidecar user remains the certificate-directory owner. Renewal uses the same write path and modes as first issuance.

## Requirement text to apply later

`REQUIREMENTS.MD` is not edited in this change. After M9 closes, apply these two replacements.

FR-20 currently ends:

> ADR-0012 requires mutual TLS for that stream and records one host-issued certificate per runtime generation. Renewal within a generation stays open.

Replace that ending with:

> ADR-0012 requires mutual TLS for that stream and records one host-issued certificate per runtime generation. ADR-0017 renews that certificate in place before it expires. The generation does not change. Authority rotation stays open.

The unresolved sentence currently reads:

> Certificate renewal within a generation, and authority rotation. Issuance, mutual TLS, and one certificate per runtime generation are recorded in ADR-0012. FR-20 requires the authenticated, encrypted stream.

Replace it with:

> Authority rotation. Issuance, mutual TLS, and one certificate per runtime generation are recorded in ADR-0012. In-place renewal of that generation certificate is recorded in ADR-0017. FR-20 requires the authenticated, encrypted stream.

## What this ADR does not decide

- Authority rotation.
- Heartbeat timing on the launcher channel.
- Whether first issuance should become an operation row.

## Qualification

This ADR does not close any gate. No qualification run is recorded. The existing suites `m4`, `runtime`, `recover`, and `br07` are rerun after the feature lands, because a required flag and a changed expiry behaviour affect them. Those reruns are not a pass until a qualification file records them.

## Consequences

A long-running generation can keep admitting jobs after the original certificate lifetime, without recreate. The cost is a short window in which a redial can fail, a journaled filesystem replacement, and a required daemon flag. Recreate remains the recovery when renewal cannot produce a usable pair.
