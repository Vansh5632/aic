# Close M9 and build the next features in parallel worktrees

Status: approved by the owner on 2026-12-29, together with ADR-0016 to ADR-0019 and the `aic network recover` fix. Git writes still need a separate request.

This is the design. After approval, each lane gets its own implementation plan in `docs/superpowers/plans/`.

## 1. Goal

1. Close M9b: all 31 gates pass on one clean commit, with a record under `docs/qualification/`.
2. At the same time, build four features in separate worktrees: certificate renewal, logs from stopped containers, interactive terminals, and an install and upgrade path.
3. Merge a feature only after M9b is closed.

Out of scope: backup encryption, a second container runtime, log storage that outlives the container, reconnectable terminals, CA rotation, and everything `ARCHITECTURE.MD` lists as deferred.

## 2. Decisions for the owner

Approving this spec accepts the default in each row unless you say otherwise.

| # | Question | Default | Alternative and its cost |
| --- | --- | --- | --- |
| D1 | How does a terminal enter the container? | `docker exec`, opened by `internal/broker`, running a small `aic-launcher terminal` wrapper | Have PID 1 own the terminal. This changes the launcher protocol and puts terminal traffic on the job control channel. |
| D2 | What happens when a terminal disconnects? | The session ends and its processes are killed. There is no reconnect. | Keep the session alive. This needs session records, a timeout and a reattach protocol. |
| D3 | How is a sidecar certificate renewed? | `aicd` reissues it in place before it expires. The generation does not change. | Recreate the environment. This interrupts the workload for a certificate. |
| D4 | How long are logs kept after a container stops? | Until that container is removed by recreate or delete | Copy logs to host storage. This needs quotas, cleanup and a backup rule. |
| D5 | How does a network recover from a host route conflict? | Manually, with `aic network recover`. This needed a code fix: recover refused a network whose only quarantine was a route conflict. | Automatic release. A flapping route could then reopen a network without review. |

D1 needs one written exception. Every Docker effect normally follows the durable-operation order in ADR-0007. A terminal has no durable state and is never retried, so ADR-0016 must state that opening one creates no operation row.

## 3. Lanes

| Lane | Branch and worktree under `.worktrees/` | Purpose | Merges |
| --- | --- | --- | --- |
| A | `m5-quota` | Fix the failed `m5` suite | Before M9 closes |
| B | `m9b-runner` | Complete the runner and produce the record | Before M9 closes |
| C | `m9-docs` | Correct outdated status text and record D5 | Before M9 closes |
| D | `feat-cert-renewal` | Renew sidecar certificates | After M9, 1st |
| E | `feat-stopped-logs` | Read logs from a stopped container | After M9, 2nd |
| F | `feat-terminals` | Interactive terminals | After M9, 3rd |
| G | `feat-install` | Install and upgrade | After M9, 4th |

There is no launcher reconnect or heartbeat lane. `aicd` opens a fresh launcher connection for each operation, so there is no long-lived connection to keep alive. Lane C records that.

`.worktrees/m3` has uncommitted changes. No lane touches it.

## 4. Base commit

Local `main` (`f5033c8`) and GitHub `main` (`bd64a9a`, the squash of PR #2) have diverged. Every lane needs the same base, so this comes first:

1. Copy the full-run logs and the lab VM Vagrant directories from `/tmp/aic-m9b-ssx4x4_3` to a directory outside `/tmp`. The logs are the only evidence of the last full run.
2. Fetch, then merge GitHub `main` into local `main`. One conflict is expected, in `cmd/aicd/main.go`. Keep PR #2's formatting and `f5033c8`'s `DockerIPAM`, `ControlNet`, `HostAddrs` and `nets.guardCreates()`.
3. Run `make test`.
4. Commit this spec and the plans. The result is the base commit, **B0**.
5. Create the seven worktrees from B0.

Each git write in this document needs the owner's explicit request when it happens.

## 5. File ownership

A lane edits only its own files. A file listed as shared is changed only as described.

| Lane | Owns |
| --- | --- |
| A | `internal/storage/**`, `test/qualification/m5/gates.sh`, ADR-0013, ADR-0015 |
| B | `test/qualification/m9b.sh`, `check-gates.sh`, `gates.tsv`, `test/qualification/m2/**` |
| C | `AGENTS.md`, `ARCHITECTURE.MD`, the roadmap, status lines in `REQUIREMENTS.MD`, ADR-0008 |
| D | `internal/supervisor/ca.go`, `internal/journal/sidecar.go`, a new `internal/journal/sidecar_renew.go`, ADR-0012, ADR-0017, `test/qualification/certs/` |
| E | `ReadLog` in `internal/api/runtime.go`, a new `internal/broker/logs.go`, ADR-0010, ADR-0018, `test/qualification/logs/` |
| F | `launcher/src/terminal.rs`, `scan_job` in `launcher/src/reap.rs`, `launcher/src/main.rs`, new `terminal.go` files in `internal/broker`, `internal/api` and `cmd/aic`, a new `proto/api/v1/terminal.proto`, ADR-0016, `test/qualification/terminal/` |
| G | The install directory chosen in ADR-0019, `docs/install.md`, the migration version check in `internal/store`, `test/qualification/install/` |

Shared files:

| File | Rule |
| --- | --- |
| `cmd/aicd/main.go`, `cmd/aicd/wire.go` | D, E and F add wiring lines only. No reformatting or moves. |
| `internal/journal/converge.go` | Only D edits it, and only to add the call that starts renewal. |
| `gen/**`, `sqlcgen/**` | Never merged by hand. Regenerate after each rebase. |
| `lab/pool-args.sh` | D and F append flags. Every script that starts `aicd` with a sidecar already sources it. |
| `cmd/aicd/barrier_rpc_test.go` | F adds its RPC classification. |
| `cmd/aic/catalog.go` | F adds the line that registers `aic env terminal`. |
| Shared docs owned by C | D to G edit the requirement rows they change, but only after rebasing on the closed M9 commit. |

Reserved numbers:

| | D | E | F | G |
| --- | --- | --- | --- | --- |
| ADR | 0017 | 0018 | 0016 | 0019 |
| Migration | 014, only if needed | none | none | none |
| `OperationRequest` field | 45 | none | none | none |

No lane changes `proto/launcher/v1`.

## 6. M9 lanes

### Lane A: storage quota

**Problem.** The `m5` suite gives the storage root an inherited XFS project ID. Since `f5033c8`, a new resource gets its own project ID before publication. XFS refuses to rename a directory into a parent that inherits a different ID, so publication fails with `invalid cross-device link`. I reproduced this on the lab VM.

There is a second problem, found by reading the code and not yet tested: the size limit is applied after the copy. An import larger than its quota would be written in full first.

**Change.**

1. In `prepareCreateFill`, call `Quotas.SetProject(stage, projid, limit)` in place of `setProjectID(stage, projid)`, so the limit exists before the first byte is copied. The check after publication stays.
2. Refuse a quota-backed create when the storage root inherits a project ID, with a message naming the cause.
3. When a create fails definitively, clear the quota and release its reservation. I found no release on that path, and `PROVISION_FAILED` has no delete transition, so the capacity appears to stay charged.
4. Change the `m5` gate to exhaust the resource's own quota. Keep the PASS line, because `gates.tsv` matches it.

**Done when.** A unit test shows the limit is set before the fill runs. On the VM, an 8 MB import with a 4 MB quota ends in `PROVISION_FAILED`, leaves no staging directory, and releases its reservation. `m5`, `m5-runtime`, `m5-hardlink`, `m5b`, `m5b-identity` and `storage` pass. Gates 0007-2, 0007-5 and 0007-7 depend on this.

### Lane B: runner and record

1. Add an `m2` suite. The runner has none today.
2. At the end of a run, write `record.md` to the log directory. It names the commit, whether the worktree was clean, the tool and kernel versions, each suite result and each gate result. It goes to the log directory because writing into the repository would make the worktree dirty.
3. State in the record that it does not close M9b unless every suite ran, every gate passed and the worktree was clean.

**Done when.** A subset run produces a record that says it does not close M9b, and the `m2` suite passes on the VM.

### Lane C: documents

1. Update status text that later work made outdated, including statements that M8 has not started and that the drift measurement has not been run. Each correction cites a file under `docs/qualification/`. If no record exists, the text says so.
2. Record D5 in ADR-0008.
3. Record that launcher connections are opened per operation, so heartbeat and reconnect timing are not needed for them.

**Done when.** Every "passed" or "closed" statement points to an existing record. M9b stays described as open until the final record is committed.

## 7. Closing M9

This part is serial because it uses the VMs.

1. Merge A, B and C into `main`, then run `make test`.
2. Run the storage suites and `m2` on the trial VM. Fix failures in the owning lane.
3. Create a fresh restore VM. The current one already holds an AIC database and CA, so the clean-install check would reject it.
4. Run the full suite once from a clean worktree. The last full run took about 44 minutes of machine time.
5. If a gate fails, fix it in its lane, merge, and repeat from step 3. Results from different commits are not combined.
6. Commit the record. That commit is **M9C**, the base for every feature merge.

## 8. Feature lanes

Each feature lane starts at B0 and works in this order: write its ADR as Proposed, get the owner's approval, write a failing test, implement, then run its VM gates.

### Lane D: certificate renewal

**Today.** A certificate is issued once per generation. When it expires, new jobs are refused until the environment is recreated.

**Design.**

- A new required flag, `--sidecar-cert-renew-before`, sets how early renewal starts. It has no compiled default and must be shorter than the lifetime.
- On each reconcile pass, `aicd` checks running runtimes. If the certificate is inside the window or already expired, it records an operation, writes the new key and certificate, then updates the serial and expiry in SQLite.
- The sidecar needs no change. It reads the files again on every dial, and its current connection stays open.
- **Crash between the files and the database:** on restart, `aicd` reads the certificate on disk. If it matches its key, was signed by this CA, and names the same runtime and generation, its serial is adopted. Otherwise a new pair is issued.
- **Redial during the switch:** the claim is rejected and the sidecar tries again after its normal redial delay.

**Done when.** With a short lifetime on the VM, a job runs across a renewal and a second job is accepted after the original expiry. A crash at a failpoint between the files and the database recovers. The old certificate is refused. The workload container ID is unchanged.

### Lane E: logs from a stopped container

**Today.** `ReadLog` refuses once the container stops. The log file is still in the container's writable layer, and I confirmed that Docker can copy it out of a stopped container.

**Design.**

- When the container is stopped, the broker copies `/run/aic-launcher/<attempt_id>.log` out and serves the same offset and size contract.
- The attempt ID comes from the database, never from the caller. Anything other than one regular file is refused, and the read is bounded by the job's `log_max_bytes`.
- The lookup uses the runtime that ran the attempt. Today it uses the environment's latest runtime, which is wrong after a recreate.
- A removed container returns a clear "log no longer available" error.
- `complete` is true only when the reader has consumed the whole file. `truncated` is true when the file has reached `log_max_bytes`, so a log of exactly that size is also reported as truncated.
- This is not a durability promise. FR-18 still excludes writable-layer data.

**Done when.** On the VM, a stopped environment returns the same bytes as the live read, at several offsets. After a recreate, the old job's log reports that it is gone. A symlink in place of the log is refused.

### Lane F: interactive terminals

**User view.** `aic env terminal <name> [-- command]` opens a shell in a running environment. The default command is `/bin/sh`.

**What the checks showed.**

- With a Docker TTY, killing the client leaves the shell and its commands running in the container.
- Without a Docker TTY, killing the client gives the process end-of-input.
- An exec shell has parent PID 0, which the launcher skips. Its children do not, so today the launcher would count them as escaped job processes and could block a job from reaching `CANCELED`.

**Design.**

- `TerminalService` has one bidirectional stream. The client sends open, input and resize messages. The server sends output and an exit code.
- `aicd` checks that the environment is running and the maintenance barrier is open. The broker then starts a non-TTY exec of `/aic-launcher terminal` as the project's user and group.
- The wrapper creates the terminal device itself, starts the command in a new session, and adopts any orphaned descendants. Resize messages reach it on stdin.
- When stdin closes, the wrapper sends a hangup, waits for a configured grace period, kills every remaining descendant and exits. This works even if `aicd` has crashed.
- `scan_job` skips any process whose parent chain reaches a process with parent PID 0, except PID 1, which also has parent PID 0. If a parent disappears during the scan, the process counts as escaped.
- **Known limit:** the user can kill their own wrapper. Its orphans then move to PID 1 and count as escaped. A cancellation stays unresolved, which is the safe direction.

**Rules kept.** A terminal does not use the job slot (FR-13). It shares the environment's mounts, network and resource budget. It receives no sidecar credentials (FR-23). Stopping the environment ends it.

**Done when.** On the VM: input, output, resize and exit codes work. The shell has the project UID, no capabilities and `NoNewPrivs`. Killing the CLI or `aicd` leaves no terminal process behind. A job can be cancelled to `CANCELED` while a terminal runs a background process. A closed barrier refuses new terminals. A stop with a terminal open completes.

### Lane G: install and upgrade

**Today.** The only installer is `lab/systemd/install.sh`, which hard-codes lab values.

**Design.**

- ADR-0019 chooses the directory and file locations. A new top-level directory needs that ADR.
- The installer checks the host, installs the binaries and units, and creates a configuration file. Values the platform requires are left empty, and the service refuses to start until they are set. Lab values are not used as defaults.
- Upgrade order: back up, stop `aicd`, replace the binaries, start `aicd` and let it migrate the database, then check the version.
- Rollback restores the backup with the previous binaries.
- An older binary must refuse a database with migrations it does not know. I found no such check in `internal/store`, so this lane confirms that and adds it. The check protects rollbacks to versions that include it, not to M9C.
- `docs/install.md` gives the commands.

**Done when.** On a fresh VM, the documented steps produce a working install, an upgrade from M9C keeps an existing project's data, and a rollback restores it. The scripts are never run on the development host.

## 9. Merging features

Features merge in the order D, E, F, G. D is small and is the only one that touches the reconcile loop. F changes the launcher. G comes last so that it packages the final set of flags and binaries.

For each feature:

1. Rebase on current `main`, starting from M9C.
2. Regenerate protobuf and sqlc output, then update the shared requirement rows.
3. Run `make test`.
4. Run the feature's own suite and the existing suites it affects:

| Feature | Existing suites |
| --- | --- |
| D | `m4`, `runtime`, `recover`, `br07` |
| E | `m3`, `launcher` |
| F | `m1`, `m3`, `m4`, `launcher`, `runtime` |
| G | `m9`, `reboot` |

5. Commit a record for the feature, then merge.

After all four, run the full suite once more. The M9 record proves only the commit it names, so it does not cover the merged features.

## 10. VM schedule

Code, unit tests and ADRs run in parallel. VM runs do not: each VM has 8 GB, the host had about 17 GB available, and swap was full.

- One VM job runs at a time, behind a single `flock` file.
- M9 work goes first. Feature gates use the VM only when no M9 run is waiting.
- Feature suites run with `SUITES=<name>` and `M9B_LAB` set to the shared lab VM. The runner already finds `test/qualification/<name>/gates.sh`.
- At most two VMs are powered on, and the second only for a restore or install test.

## 11. Risks

| Risk | Response |
| --- | --- |
| An M9 fix changes code a feature depends on | Features rebase on M9C and rerun the affected suites |
| Features wait a long time if M9 keeps failing | Expected with this approach. M9 has priority on the VM. |
| An ADR is rejected after code exists | No feature code before its ADR is approved |
| Two lanes edit the same file | The ownership table, wiring-only edits, and regenerated output |
| `/tmp` is cleared before the logs are copied | Copying them is the first step |

## 12. Finished

- M9b has a committed record for one clean commit with all 31 gates passing.
- Each feature has an accepted ADR, updated requirements, passing unit tests and its own VM record.
- One full run passes on the final commit with all features merged.
