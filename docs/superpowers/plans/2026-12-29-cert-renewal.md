# Sidecar certificate renewal

> **For agentic workers:** ADR-0017 is Proposed. Do not start Task 1 until the owner approves that record. Write the failing test first, see it fail for the expected reason, then implement. Do not apply nftables, start a VM, or run the gate script on the development host. Prefix Go and Cargo commands with `GOFLAGS=-p=4 CARGO_BUILD_JOBS=4`. Do not commit unless the owner asks.

**Goal:** Renew a runtime generation's sidecar certificate in place, with a journaled write, crash adoption, and a required `--sidecar-cert-renew-before` flag.

**Architecture:** `internal/supervisor` reads and writes the certificate files. `internal/journal` records `SIDECAR_CERT_RENEW`, decides the window, and updates SQLite. `Loop.Pass` starts that work. The sidecar binary stays unchanged. Registration still requires the stored serial.

**Tech stack:** Go, the existing SQLite journal, the existing host CA in `internal/supervisor`, qualification under `test/qualification/certs/`.

**Worktree:** `/home/vansh5632/aic/.worktrees/feat-cert-renewal`

**Design:** `/home/vansh5632/aic/docs/superpowers/specs/2026-12-28-m9-close-and-parallel-features-design.md` section 8, Lane D. Do not copy that file into the worktree.

**ADR:** `docs/adr/0017-sidecar-certificate-renewal.md`

---

## Files

| Path | Change |
| --- | --- |
| `docs/adr/0017-sidecar-certificate-renewal.md` | Already written. Status stays Proposed until the owner accepts it. |
| `docs/adr/0012-sidecar-control-presence.md` | After approval, replace the sentences ADR-0017 names. Not in this ADR phase. |
| `proto/api/v1/metadata.proto` | Add `string sidecar_cert_serial = 45` to `OperationRequest`. Lane D does not own this file. See the ownership note below. |
| `internal/supervisor/ca.go` | Add `InspectClient`. Keep `Issue` write order. |
| `internal/supervisor/ca_test.go` | Adoption and mismatch tests. |
| `internal/journal/sidecar.go` | Extend `CertIssuer`. Keep first issuance in `ensureSidecar`. |
| `internal/journal/sidecar_renew.go` | New. Window test, operation, adopt or issue, observe. |
| `internal/journal/sidecar_renew_test.go` | New. Journal, crash, admission, barrier tests. |
| `internal/journal/converge.go` | Add `SidecarCertRenewBefore` to `Policy`. Call renewal from `Pass` only. |
| `cmd/aicd/main.go` | Flag, required-flag list, validation, wiring. Wiring only. |
| `cmd/aicd/wire.go` | `certIssuer.InspectClient`. Wiring only. |
| `lab/pool-args.sh` | Append `--sidecar-cert-renew-before` with the lab fixture the owner names. |
| `test/qualification/certs/gates.sh` | New VM gate script. |
| `test/qualification/certs/` claim helper | Reuse `test/qualification/m4/claim` if the runner can stage it. Do not edit the m4 claim unless a missing flag forces a copy. |

Do not edit `cmd/aic-sidecar/main.go`. Do not add migration 014. Do not edit `internal/admission/supervisor.go`.

Shared docs owned by lane C, including the FR-20 row in `REQUIREMENTS.MD`, wait until the rebase onto the closed M9 commit.

---

## Lab fixture

`--sidecar-cert-lifetime` in the lab is `24h`. The renew-before fixture is not chosen. The owner names a duration shorter than `24h` before Task 8. The VM gate uses its own short lifetime and a shorter renew-before, both passed on the command line. Neither number is compiled.

Until that fixture exists, every `aicd` start that sources `lab/pool-args.sh` will fail the required-flag check. Task 7 adds the flag to `pool-args.sh` only after the owner names the value.

---

## Task 1: Read an on-disk client pair

**Files:** `internal/supervisor/ca.go`, `internal/supervisor/ca_test.go`

**Add:** `func (a *Authority) InspectClient(runtimeID string, generation int64) (Issued, error)`

`InspectClient` loads `client.crt` and `client.key` from `Dir(runtimeID)`. It returns an error unless the key belongs to the certificate, `CheckSignatureFrom` the authority succeeds, and `RuntimeIdentity` returns the same runtime id and generation. It returns the serial as `serial.Text(16)` and `NotAfter` in UTC. It does not write.

**Failing tests:**

- `TestFR21InspectClientAcceptsIssuedPair` — `Issue` then `InspectClient` returns the same serial, runtime, and generation.
- `TestFR21InspectClientRejectsKeyMismatch` — after `Issue`, replace `client.key` with another issued key. `InspectClient` fails.
- `TestFR21InspectClientRejectsOtherGeneration` — `InspectClient(runtimeID, generation+1)` fails.
- `TestFR21InspectClientRejectsOtherAuthority` — a pair issued by a second `Open` in another directory fails against this authority.

**Commands:**

```bash
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/supervisor/ -count=1 -run 'TestFR21InspectClient'
```

Expect the new tests to fail with `InspectClient` undefined. After the implementation, the same command passes.

---

## Task 2: OperationRequest field 45

**Files:** `proto/api/v1/metadata.proto`, then generated `gen/`

**Add** to `OperationRequest`:

```protobuf
string sidecar_cert_serial = 45;
```

Do not reuse fields 34 through 43. Do not move field 44.

**Failing test:** `internal/journal/sidecar_renew_test.go` `TestFR20RenewFingerprintIncludesSerial`

Build two `OperationRequest` values that differ only in `sidecar_cert_serial`. `journal.Fingerprint` must differ. Until field 45 exists, the generated struct has no such field and the test does not compile.

**Commands:**

```bash
buf lint
buf generate
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/journal/ -count=1 -run TestFR20RenewFingerprintIncludesSerial
```

This task waits on a proto edit the ownership table does not give Lane D. If the owner does not grant that edit, stop and report. Do not put the serial in `name`.

---

## Task 3: Flag validation

**Files:** `cmd/aicd/main.go`, and a new `cmd/aicd/cert_renew_flag_test.go` if a unit test can call the validator without starting the daemon. If `main` cannot be tested without a full flag set, put `validateCertRenewBefore(lifetime, renewBefore time.Duration) error` in `cmd/aicd` and test that function.

**Rules from ADR-0017:**

- `requireFlags` includes `sidecar-cert-renew-before`.
- Missing flag: error names the flag.
- Duration `<= 0`: refuse.
- Duration `>= --sidecar-cert-lifetime`: refuse.
- No default in `flag.Duration`.

**Failing tests:**

- `TestFR20RenewBeforeRequired`
- `TestFR20RenewBeforeMustBePositive`
- `TestFR20RenewBeforeShorterThanLifetime`

**Commands:**

```bash
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./cmd/aicd/ -count=1 -run 'TestFR20RenewBefore'
```

Do not add the flag to `lab/pool-args.sh` in this task.

---

## Task 4: Journal the renewal write

**Files:** `internal/journal/sidecar.go`, `internal/journal/sidecar_renew.go`, `internal/journal/sidecar_renew_test.go`, `internal/journal/converge.go`

**`CertIssuer`:** add

```go
Inspect(runtimeID string, generation int64) (CertMaterial, error)
```

`Issue` stays the writer.

**`Policy`:** add `SidecarCertRenewBefore time.Duration`. `sidecarEnabled` also requires that duration `> 0` and shorter than the issuer lifetime if the loop can see the lifetime. If the loop cannot see the lifetime, `cmd/aicd` remains the check, and the loop still refuses a non-positive renew-before.

**`sidecar_renew.go` functions:**

- `func (l *Loop) renewSidecarCertificates(ctx context.Context) error` — list environments, skip deleted, load latest runtime, reconcile an unfinished `SIDECAR_CERT_RENEW` for that runtime, then start renewal when the window test is true.
- `func (l *Loop) renewOne(ctx context.Context, env sqlcgen.Environment, runtime sqlcgen.RuntimeInstance) error`
- `func (l *Loop) reconcileRenew(ctx context.Context, op sqlcgen.Operation) error`
- `func clientPairAdoptable(...)` — the four ADR-0017 checks.

**`Pass`:** after the `Closed` check, and before `ListEnvironments` is used for `one`, or immediately after the environment loop, call `renewSidecarCertificates`. The ownership rule allows only the call. Put the call in `Pass`. Keep the body in `sidecar_renew.go`.

**Order inside `renewOne`:** `journal.Begin`, `journal.Authorize`, inspect or `Issue`, `hit("after_sidecar_renew_cert")`, `SetSidecarCertificate`, `journal.Observe` to `SUCCEEDED`.

Hit `after_sidecar_renew_intent` after `Begin` when the operation was created. Hit `after_sidecar_renew_key` only if `Issue` is split; otherwise the key-only window is tested by writing a mismatched key in the test and calling reconcile. Prefer a failpoint inside `Authority.Issue` named `after_sidecar_renew_key` only if `Issue` can call `journal.Hit` without importing journal from supervisor. Supervisor must not import journal. Put the key failpoint in the journal after a test double, or add `Issue` hooks in `ca.go` that the test uses. The VM gate needs `after_sidecar_renew_cert` in the journal process, which is `aicd`. `journal.Hit` already reads `AIC_FAILPOINT`.

**Failing tests:**

- `TestFR20RenewRecordsOperationBeforeWrite` — with `Now` inside the window, one pass creates `SIDECAR_CERT_RENEW` and then changes the stored serial. `AIC_FAILPOINT=after_sidecar_renew_intent` leaves the old serial and an open operation.
- `TestFR20RenewDoesNotRunOutsideWindow` — `not_after` further ahead than renew-before. Serial unchanged. No operation.
- `TestFR20RenewKeepsGenerationAndRuntimeID` — after renewal, generation and runtime id are unchanged. Serial and `not_after` changed.
- `TestFR20ExpiredCertificateIsRenewed` — stored `not_after` in the past. One pass stores a future `not_after`.
- `TestFR20StoppedRuntimeIsRenewed` — observed `STOPPED`, serial stored, `not_after` inside the window. Files and serial change. No sidecar start.
- `TestFR108RenewRefusesRepeatWithoutInspect` — an `UNCERTAIN` renew whose files are unreadable does not call `Issue` until inspect returns.

Use a fake `CertIssuer` that records `Issue` calls and can write a real temporary directory, or a real `supervisor.Authority` in `t.TempDir()`. A fake that returns success without writing files is not a valid substitute.

**Commands:**

```bash
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/journal/ -count=1 -run 'TestFR20|TestFR108Renew'
```

---

## Task 5: Crash adoption and the serial window

**Files:** `internal/journal/sidecar_renew.go`, `internal/journal/sidecar_renew_test.go`, `internal/admission/admission_test.go` only if an existing serial test needs a comment. Do not change `RegisterSupervisor`.

**Failing tests:**

- `TestFR20AdoptPairAfterCrashBetweenFilesAndDatabase` — write a new adoptable pair, leave the stored serial as the old serial, insert an `EXECUTING` `SIDECAR_CERT_RENEW` whose payload names that old serial. Reconcile adopts the on-disk serial. `Issue` is not called.
- `TestFR20RejectAdoptWhenKeyDoesNotMatch` — new key, old certificate, stored old serial. Reconcile calls `Issue`. The adopted serial is not the old serial.
- `TestFR20RejectAdoptWhenGenerationDiffers` — on-disk URI names another generation. Reconcile does not adopt.
- `TestFR20RejectAdoptWhenSignedByAnotherCA` — on-disk pair from another authority. Reconcile does not adopt.
- `TestFR21OldSerialStillRegistersBeforeDatabaseUpdate` — stored serial is the old serial. `RegisterSupervisor` with the old serial succeeds. The same call with the new serial is rejected.
- `TestFR21NewSerialRegistersAfterDatabaseUpdate` — after `SetSidecarCertificate` with the new serial, the old serial is rejected and the new serial is accepted.
- `TestFR20RenewCertFailpointLeavesOldSerial` — `AIC_FAILPOINT=after_sidecar_renew_cert`. Files hold the new pair. Database holds the old serial. Restart reconcile adopts.

`TestFR21OldSerialStillRegistersBeforeDatabaseUpdate` belongs in `internal/admission` if it only needs `RegisterSupervisor`. Lane D does not own `internal/admission`. Prefer to keep that assertion in `internal/journal` by calling the same store columns the registrar reads, and add a journal test that the stored serial is still the old one after `after_sidecar_renew_cert`. The admission serial rule is already tested. Do not edit admission unless the owner grants it.

**Commands:**

```bash
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/journal/ -count=1 -run 'TestFR20Adopt|TestFR20RejectAdopt|TestFR20RenewCertFailpoint|TestFR21'
```

---

## Task 6: Barrier, restore-pending, and repeated failure

**Files:** `internal/journal/sidecar_renew_test.go`, `internal/journal/converge.go` only for the `Pass` call already added.

**Failing tests:**

- `TestFR66RenewSkippedWhenBarrierClosed` — close the maintenance barrier. A runtime inside the window keeps its serial. No `SIDECAR_CERT_RENEW` row.
- `TestFR65RenewSkippedWhenRestorePending` — set restore pending. Same assertion.
- `TestFR20RenewIssueFailureLeavesStoredSerial` — issuer `Issue` returns an error. Stored serial unchanged. Operation not `SUCCEEDED`. A later pass with a working issuer completes.
- `TestFR28RenewDoesNotFailRunningJob` — seed a `RUNNING` job and a connected supervisor. Renewal succeeds. Job stays `RUNNING`.
- `TestFR13RenewDoesNotTakeJobSlot` — renewal while a job is `RUNNING` does not insert a second job.

**Commands:**

```bash
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./internal/journal/ -count=1 -run 'TestFR66Renew|TestFR65Renew|TestFR20RenewIssueFailure|TestFR28Renew|TestFR13Renew'
```

---

## Task 7: Wire the daemon and the lab flag

**Files:** `cmd/aicd/main.go`, `cmd/aicd/wire.go`, `internal/journal/converge.go` (`Policy` field already added), `lab/pool-args.sh`

**`main.go`:**

- `flag.Duration("sidecar-cert-renew-before", 0, ...)`
- add the name to `requireFlags`
- validate as Task 3
- pass the duration into `journal.Policy`

**`wire.go` `certIssuer`:**

```go
func (c certIssuer) Inspect(runtimeID string, generation int64) (journal.CertMaterial, error)
```

Call `auth.InspectClient`. No other edits in `wire.go`.

**`lab/pool-args.sh`:** append one line:

```bash
--sidecar-cert-renew-before "$SIDECAR_CERT_RENEW_BEFORE"
```

and set `SIDECAR_CERT_RENEW_BEFORE` in the lab env file the owner names. Do not invent the value. If the owner has not named it, stop.

Scripts that pass `--sidecar-cert-lifetime` themselves and also expand `AIC_POOL_ARGS` receive the new flag from `pool-args.sh`. Scripts that start `aicd` with sidecar flags and do not source `pool-args.sh` will fail to start. Those files are not owned by Lane D. List them in the implementation report.

**Failing test:** `TestFR20DaemonRequiresRenewBefore` in `cmd/aicd`, or the Task 3 tests if they already cover the required list.

**Commands:**

```bash
GOFLAGS=-p=4 CGO_ENABLED=1 go test ./cmd/aicd/ ./internal/journal/ ./internal/supervisor/ -count=1
GOFLAGS=-p=4 CARGO_BUILD_JOBS=4 make test
```

---

## Task 8: VM gate script

**Files:** `test/qualification/certs/gates.sh`, and any helper that script needs under `test/qualification/certs/`

Write the script. Do not run it on the development host. The owner runs it on the lab VM when a VM slot is free.

The script refuses to run unless `hostname` is `aic-lab` and the user is root. It sources `lib.sh`. It builds nothing; the runner stages binaries.

**Lab values for this gate only, passed by the script, not compiled:**

- `--sidecar-cert-lifetime 30s`
- `--sidecar-cert-renew-before 10s`
- `--sidecar-redial 1s`

Those numbers are experimental. They are not platform defaults.

**Sequence:**

1. Start `aicd` with the short lifetime and renew-before. Missing renew-before on a second start must fail.
2. Create, configure, and start an environment. Wait for `RUNNING` and a connected supervisor.
3. Record the workload container id, runtime id, generation, and serial.
4. Submit a job that sleeps longer than the original lifetime. Wait until the stored serial changes and `not_after` moves forward. The job stays `RUNNING` or finishes `SUCCEEDED`. The workload container id is unchanged. The generation is unchanged.
5. After the original `not_after`, submit a second job. It is accepted and finishes `SUCCEEDED`.
6. Copy the previous certificate directory before renewal if the script saved it, or keep the serial from step 3 and present a saved copy. A new dial with the old certificate is refused.
7. Start a second environment. Set `AIC_FAILPOINT=after_sidecar_renew_cert`. Wait until the daemon exits at that failpoint. Restart without the failpoint. The stored serial matches the files. The sidecar connects. The workload container id is unchanged.
8. Close the maintenance barrier if the CLI can do that through backup. A certificate inside the window is not renewed while the barrier is closed. Open the barrier. Renewal then proceeds.

If backup cannot be invoked from this suite without lane B's runner, CR-06 stays a unit test (`TestFR66RenewSkippedWhenBarrierClosed`) and the VM script prints `FAIL CR-06 barrier close is not available in this suite` rather than a false PASS.

**PASS lines the script must print, exactly:**

```text
PASS CR-01 aicd refuses to start when sidecar-cert-renew-before is missing
PASS CR-01 aicd refuses to start when sidecar-cert-renew-before is not shorter than the lifetime
PASS CR-02 job ran across renewal
PASS CR-02 workload container id unchanged
PASS CR-02 runtime generation unchanged
PASS CR-02 stored serial changed
PASS CR-03 second job accepted after the original expiry
PASS CR-04 crash after the certificate write recovered
PASS CR-04 sidecar registered after recovery
PASS CR-05 previous certificate refused on a new dial
PASS CR-06 closed barrier did not renew
PASS CR-06 renewal ran after the barrier opened
```

**Commands, on the lab VM only, after the runner stages the suite:**

```bash
SUITES=certs M9B_LAB=/home/vansh5632/aic/lab ./test/qualification/m9b.sh
```

Lane B owns `m9b.sh`. Until `certs` is added to `all_suites`, run the staged `certs/gates.sh` the same way `m4.sh` runs `m4/gates.sh`. Do not edit `m9b.sh` in this lane.

A pass is not recorded until `docs/qualification/` holds the run. This plan does not write that file.

---

## Task 9: Rerun affected suites

After Tasks 1 through 8, on the lab VM, rerun `m4`, `runtime`, `recover`, and `br07`. The m4 expiry checks currently expect a submit to be refused after a 30-second lifetime. After renewal, that daemon renews instead. `test/qualification/m4/gates.sh` is not owned by Lane D. The implementation report must name the exact m4 edits required. Do not change those PASS lines in this lane.

Also list every script that starts `aicd` with sidecar flags and does not receive `AIC_POOL_ARGS`. Each needs `--sidecar-cert-renew-before` or it will refuse to start.

---

## Task 10: Amend ADR-0012 and the requirement row

After the owner approves ADR-0017, and after the rebase onto the closed M9 commit:

- Edit ADR-0012 to replace the sentences ADR-0017 names. Leave authority rotation open.
- Set ADR-0017 status to accepted only when the owner says so.
- Edit the FR-20 row and the unresolved certificate-renewal sentence in `REQUIREMENTS.MD`. Lane C owns those files until that rebase. Do not edit them before then.

---

## Done when

- ADR-0017 is approved.
- `make test` passes in this worktree.
- The certs gate script has printed every PASS line above on the lab VM.
- A qualification file records that run.
- `m4`, `runtime`, `recover`, and `br07` have been rerun, and any failure caused by the new required flag or by renewal is fixed in the owning lane.

Until the qualification file exists, no gate in ADR-0017 is passed.
