# ADR-0016: Interactive Terminals

- **Status:** Accepted, 2026-12-29. No qualification run is recorded.
- **Date:** 2026-12-29
- **Scope:** One interactive terminal session in a running workload container. No reconnect. No durable session record.
- **Related:** ADR-0002, ADR-0003, ADR-0006, ADR-0007, ADR-0010, ADR-0011, ADR-0013, ADR-0014, ADR-0015, FR-05, FR-13, FR-14, FR-23, FR-26, FR-27, FR-32, FR-35, FR-36, FR-93, FR-104, FR-110

## How to read this record

| Kind | Meaning |
| --- | --- |
| Approved decision | Chosen by the owner on 2026-12-29. Implementation follows it. |
| Specification choice | Required to make an approved decision executable against the current code. A review can reject the choice without reopening the decision. |
| Experimental parameter | A number the operator supplies. The platform has no compiled default. A missing value refuses the configuration. A lab value is a fixture for one experiment, not a platform default. |

The owner accepted this ADR on 2026-12-29, including the four lab fixture values. No qualification run is recorded. A gate is unrun until a file under `docs/qualification/` records it.

## Context

FR-05 says an environment can host interactive terminals. FR-13 says interactive shell processes are distinct and are not fully managed as jobs. ADR-0003 separated a terminal session from a managed job and left the disconnect policy open. `ARCHITECTURE.MD` still lists terminal reconnect as open. The owner approved design D1 and D2: enter with `docker exec` and a small wrapper, and end the session when the client disconnects.

The current code does not open a terminal. Jobs use the launcher as PID 1 and a broker-owned Docker Attach session (ADR-0006, ADR-0010). `internal/broker` is the only package that opens the Docker client. `scan_job` in `launcher/src/reap.rs` skips a process whose parent PID is 0, and it counts every other process outside the job process group as escaped. `ClassifyLauncherObservation` in `internal/lifecycle/runtime.go` refuses a terminal job event while any escaped PID is present.

Facts measured on the lab VM, supplied for this ADR:

- `docker exec -it`, then `SIGKILL` of the client: the shell and its running command stay alive in the container.
- `docker exec -i` without a TTY, then `SIGKILL` of the client: the process received EOF on stdin and exited.
- An exec process has parent PID 0 inside the container, and its children have that exec process as parent. `scan_job` skips only `ppid == 0`, so those children count as escaped today.
- An exec as uid 1001 in a container with `no-new-privileges` had `CapEff` 0 and `NoNewPrivs` 1.

It is inferred, not measured, that an `aicd` crash gives the same stdin EOF as a killed Docker client. The qualification plan includes a gate for that inference.

Workload create already mounts the static launcher read-only at `/aic-launcher`, sets `no-new-privileges:true`, and drops `NET_ADMIN`, `NET_RAW`, and `SYS_ADMIN` (`internal/broker/runtime.go`). PID 1 is that launcher and runs as root. A managed job drops to the project user, or to `--job-uid` / `--job-gid` when remap is off (`internal/journal/converge.go`, `spawn_job` in `launcher/src/spawn.rs`). `/run/aic-launcher` is created by PID 1 with mode `0700` (`launcher/src/log.rs`). Sidecar certificates live in the sidecar container at `/run/aic-sidecar`. The workload has no such mount.

## Decision

Use a broker-owned, non-TTY `docker exec` of `/aic-launcher terminal` as the project identity. The wrapper creates the PTY, starts the command in a new session, and kills its descendants when stdin closes. A terminal has no durable state and is never retried. Opening one creates no operation row.

```text
aic env terminal
      |
      v
TerminalService stream on aicd
      |
      v
internal/broker  docker exec -i   (no TTY)
      |
      v
Workload container
  /aic-launcher          PID 1, job control, unchanged
  /aic-launcher terminal wrapper, project uid
        |
        +-- PTY
        +-- command in a new session
```

The launcher protocol in `proto/launcher/v1` does not change. Job launch, inspect, cancel, and log read stay on the Attach session.

## Why docker exec is acceptable here

ADR-0006 rejects direct Docker Exec as the primary path for a **managed job**. A job needs an attempt identity, durable observation, cancellation evidence, and a rule against replaying an ambiguous launch. Exec gives none of those. ADR-0014 M6.5 forbids `docker exec` as the **cancellation** fallback: when the launcher cannot finish `Cancel`, the broker stops the container. That fallback must work when the PID budget is full, and it must not start another process to kill a job.

A terminal is not a job. FR-13 already says so. D2 ends the session on disconnect, so there is no reconnect, no attempt record, and no replay. The wrapper, not Docker's TTY, owns hangup. The measured `-it` leftover is why the exec is non-TTY: without a Docker TTY, a killed client closes stdin.

This exception does not reopen ADR-0006 for jobs, and it does not reopen M6.5 for cancellation. A job cancel still uses the launcher channel. A failed cancel still stops the container. Neither path calls `docker exec`.

## Durable-operation exception

ADR-0007 and ADR-0011 require this order for a Docker, systemd, filesystem, nftables, or gateway change: commit a durable operation, perform the effect, inspect, and reconcile. Create, delete, and job launch are not retried blindly.

Opening a terminal creates no operation row and is never retried. Reasons:

- The session has no durable identity. After a crash there is nothing to reconcile.
- D2 ends the session on disconnect. A retry would start a second shell the caller did not ask to keep.
- A missing observation is not treated as "the exec did not happen" and then repeated. The stream fails. The caller may open a new terminal. That is a new request, not a retry of the old one.

The broker still inspects the exec after the stream ends, so it can report an exit code. That inspection does not create a journal row.

Specification choice: `aicd` keeps an in-memory count of open terminals per environment. The count dies with the process. After restart the old exec stdin is closed, so the wrappers are expected to exit. That expectation is the inferred EOF gate, not a recovered session table.

## Wrapper: `aic-launcher terminal`

`launcher/src/main.rs` currently treats `--version` and otherwise calls `aic_launcher::run()`, which is the PID 1 loop. A first argument `terminal` selects the wrapper. Any other argument keeps today's behaviour. The PID 1 path does not gain a terminal verb on its control stream.

The broker starts:

```text
/aic-launcher terminal --grace-ms <n> --max-message-bytes <m> --rows <r> --cols <c> [--term <TERM>] -- <argv...>
```

Empty `argv` becomes `/bin/sh`. `--grace-ms` is required and comes from daemon configuration. The wrapper does not choose a duration. `--max-message-bytes` is the same required daemon value as `--terminal-max-message-bytes`. `--rows` and `--cols` come from the open message. `--term` is present only when the open message named `TERM`.

The static launcher may use only its existing crates: `libc` 0.2.191 and `rustix` 0.38. `libc` already exposes `posix_openpt`, `grantpt`, `unlockpt`, `ptsname_r`, `TIOCSCTTY`, `TIOCSWINSZ`, and `PR_SET_CHILD_SUBREAPER`. `rustix` 0.38 has `pty` and `termios` features, but `launcher/Cargo.toml` does not enable them. The wrapper uses `libc`, matching `spawn.rs`. No new crate and no `Cargo.toml` change.

### Stdin framing

The exec is non-TTY, so stdin is a byte pipe. Docker would reject `ConsoleSize` on a non-TTY exec (`getConsoleSize` in the Engine client returns an error unless TTY is enabled). Resize therefore travels on this pipe, not as a Docker TTY size.

Each client-to-wrapper message is:

| Offset | Size | Meaning |
| --- | --- | --- |
| 0 | 1 | Type: `1` input, `2` resize, `3` end of input |
| 1 | 4 | Payload length, big-endian `u32` |
| 5 | length | Payload |

Input payload is raw bytes written to the PTY master. Resize payload is two big-endian `u16` values: rows, then columns. End of input has no payload. A length above the configured maximum message size, an unknown type, or a resize payload that is not 4 bytes, ends the wrapper: it runs the hangup sequence and exits non-zero. Stdout of the wrapper is raw PTY master bytes. Stderr is diagnostic text and is not terminal output.

The wrapper's stdin, PTY master, and stdout are non-blocking, or they are polled. A full stdout, for example a slow client while `aicd` is still alive, must not stop the wrapper from seeing EOF on stdin and starting hangup. A host test covers this with a stdout pipe that nobody reads.

When the command exits, the wrapper drains the PTY master to EIO or EOF and flushes stdout while stdin is still open. After stdin EOF, a stuck stdout must not block exit. Input that cannot be written to the master stays in a bounded pending buffer. The wrapper polls the master for `POLLOUT` and stops reading stdin while that buffer is full, but still notices stdin hangup. The child restores `SIGPIPE` to the default and clears the signal mask before exec. Only one place reaps children. After grace, kill is repeated until no descendant remains. The wrapper does not signal a child PID it has already reaped.

The first bytes on stdin are not an open message. The broker has already placed identity, command, grace, size, and optional `TERM` on argv. The wrapper does not read a user, a container id, or an environment map from stdin.

### End of input is not a disconnect

A client can finish sending and still read, for example `printf 'exit 7\n' | aic env terminal web`. The owner decided on 2026-12-29 that this ends input the way Ctrl-D does, and that only a lost client hangs up. `aicd` sends an end-of-input frame and keeps the exec stdin open. EOF on the wrapper's stdin still means the client or `aicd` is gone.

After that frame, whenever the command has read all of its input and the PTY has nothing queued, the wrapper writes the terminal's own `VEOF` character. It repeats this while the command runs. A closed pipe reports its end to every later reader in the same way, and a single character can be lost while a line-editing shell changes the terminal mode.

A command that never reads its input runs until it finishes. A program that puts the terminal in raw mode receives the character as a byte, as it would from a keyboard. In a line-editing shell, a last line without a newline is not run, and the session stays open until the client disconnects.

### PTY, session, and controlling terminal

1. Set `PR_SET_CHILD_SUBREAPER` so orphaned descendants reparent to the wrapper, not to PID 1.
2. Set `PR_SET_DUMPABLE` to 0, matching PID 1 in `runtime.rs`.
3. `posix_openpt(O_RDWR | O_NOCTTY)`, then `grantpt`, `unlockpt`, and `ptsname_r`.
4. Apply the initial window size with `TIOCSWINSZ` on the master.
5. Open the slave with `O_NOCTTY`, then fork. The child calls `setsid`, `ioctl(TIOCSCTTY)`, `dup2` of the slave onto stdin, stdout, and stderr, closes other descriptors, restores `SIGPIPE` to the default, clears the signal mask, and `execve`s the command.
6. The parent keeps the master. It copies framed stdin to the master, copies master bytes to stdout, and applies resize with `TIOCSWINSZ`.

The child does not drop privileges. Docker already started the wrapper as the project user. See Privileges.

The wrapper builds a fresh environment for the command. It does not pass its own environment through. The list is `PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin`, `HOME=/`, `USER` and `LOGNAME` set to the numeric uid as text, and `TERM` only when `--term` was given. A caller cannot add other variables.

### Hangup, grace, and kill

When stdin reaches EOF, or a framing error ends the session:

1. Send `SIGHUP` to the session (the process group of the command, which `setsid` made the session leader).
2. Wait the configured grace.
3. Send `SIGKILL` to every remaining descendant of the wrapper, found by walking `/proc`. Repeat until none remain.
4. Reap adopted children in one place only.
5. Drain the master and flush stdout, then exit.

If the command exits on its own, the wrapper reaps remaining descendants with the same hangup sequence, then exits with the command's status: the exit code, or `128` plus the terminating signal.

Grace of `0` is legal and means `SIGKILL` without waiting, matching launcher `Cancel` with `grace_ms` of 0. A missing grace refuses wrapper start.

The grace is daemon configuration: required flag `--terminal-hangup-grace`. The broker copies it to `--grace-ms`. There is no compiled default. The owner set the lab fixture on 2026-12-29: `5s`. That value lives only in `lab/`. The three ADR-0002 job and runtime durations stay separate. This grace is not one of those three.

Because hangup is driven by stdin EOF inside the container, a killed CLI or a crashed `aicd` can end the session without `aicd` sending a signal. That is the measured non-TTY result for a killed client, and the inferred result for an `aicd` crash.

## Privileges

The measured exec as uid 1001 had `CapEff` 0 and `NoNewPrivs` 1. A process with the same UID can see and signal the wrapper. FR-32 already says V1 is owner-operated isolation, not a sandbox for hostile code.

Two placements were compared.

| Placement | What it does | Cost |
| --- | --- | --- |
| Exec as the project user and group | Matches the design. Matches the measured credential set. The wrapper never holds capabilities. It cannot read `/run/aic-launcher` (`0700`, owned by root PID 1). | A job or shell of the same UID can signal the wrapper. |
| Exec as root, then drop privileges before `exec`, as `spawn_job` does | The hangup process could stay root, so a same-UID job could not kill it. | The wrapper starts with the container's remaining capabilities. Workload `CapDrop` is only `NET_ADMIN`, `NET_RAW`, and `SYS_ADMIN`. Root can read `/run/aic-launcher`. A failed drop leaves a capable root process. After a successful drop the shell is the same UID as the job anyway. |

**Recommendation: exec as the project user and group.** Identity is the same source jobs use: `storage.Service.JobIdentity` when remap allocated a project uid, otherwise `--job-uid` and `--job-gid`. The broker sets Docker `User` to `uid:gid` in numeric form. It does not set `Privileged`.

The existing `/aic-launcher:ro` mount is enough: the wrapper is the same binary PID 1 already runs. The binary must be executable by the project user. The VM gate checks that. The wrapper adds no mount. It does not receive sidecar certificates, the Docker socket, or launcher log files. FR-23 stays a mount and credential rule. Same-UID `/proc` visibility of the wrapper is accepted under FR-32. It is not a new platform-granted credential path.

**Known limit.** The user can kill their own wrapper. Its orphans then move to PID 1. After the `scan_job` change below, those orphans no longer have a `ppid == 0` ancestor other than PID 1, so they count as escaped. A cancellation stays unresolved. That is the safe direction: incomplete cleanup is not recorded as `CANCELED`.

## `scan_job`

Today `scan_job` skips `pid == self` and `ppid == 0`. An exec wrapper has `ppid == 0`. Its children have the wrapper as parent, so they are counted as escaped. A job cancel during a terminal with a background process can then fail to reach `CANCELED`, because `ClassifyLauncherObservation` treats any escaped PID as incomplete cleanup.

The design sentence "skip any process whose parent chain reaches a process with parent PID 0" is unsafe if applied literally. PID 1 has parent PID 0. Every process in the container has PID 1 as an ancestor. That rule would skip every escaped job process and would weaken FR-26 evidence. This ADR does not adopt that sentence.

The rule this ADR adopts:

1. Take one snapshot of `/proc` for the scan. Walk parents only in that snapshot, to limit PID-reuse races.
2. Skip PID 1. PID 1 has `ppid == 0` and is not a foreign exec root.
3. A process with `ppid == 0` other than PID 1 is a foreign exec root. Skip it.
4. Walk the parent chain in the snapshot. If the walk reaches a process with `ppid == 0` whose pid is not 1, the process belongs to that exec tree. Skip it.
5. If the walk reaches PID 1, stop. The process is not skipped by this rule.
6. If a parent is missing from the snapshot, unreadable, or the walk cycles, count the process as escaped.
7. A process still in the job process group is checked before the parent walk. It sets `group_empty = false` and is not listed as escaped, even if its parent is missing from the snapshot. An exec tree is in another session and cannot join that group.
8. Any remaining process is escaped. An escaped process of a job must still be found.

A real escaped job process cannot hide by this rule. The job leader is a child of PID 1, so its parent is 1, not 0. Descendants that leave the job group still walk to PID 1 unless they are adopted by a foreign exec. A job process cannot change its parent to the wrapper. `ptrace`, `kill`, or injection does not reparent. If a job process makes itself a subreaper and later adopts a terminal orphan, that orphan's chain walks to the job and then to PID 1, so it counts as escaped. Cancellation stays unresolved. Safe direction.

If a parent disappears during the scan, counting the process as escaped can keep a job in `CANCELING` until a later scan. That can delay `CANCELED`. It does not invent `CANCELED`. Job evidence is not weakened.

Same-UID interference remains possible: a job can signal or, if dumpable, ptrace a terminal process. The wrapper sets dumpable 0 to make ptrace of the wrapper itself harder. Terminal children may still be dumpable. FR-32 does not claim otherwise. That interference does not remove a real escaped job PID from `escaped_pids`.

`release_escaped_log` in `launcher/src/runtime.rs` still runs when `escaped_pids` is non-empty after the leader is reaped and the group is empty. Terminal children must not appear in that list, or a live terminal would look like an escaped job and would cut the job log. The parent-chain skip is what keeps that from happening.

## Limits

A cap on concurrent terminals is needed. Each session costs processes inside the environment PID ceiling. Without a cap, a client can exhaust that ceiling and block a job. The cap is per environment. It is required configuration: `--terminal-max-per-environment`. There is no compiled default. The lab fixture is `4`. The slot is released on every exit path.

A terminal does not receive a second allocation (FR-14, FR-104). Its processes count in the environment's existing PID, CPU, and memory ceilings (FR-93). Opening a terminal does not go through start admission. If the PID ceiling is full, the exec or the wrapper fork fails, and the stream returns an error. The platform does not raise the ceiling.

Maximum stdin or stdout message size is required configuration: `--terminal-max-message-bytes`. The lab fixture is `65536`. The daemon holds one output chunk per terminal. When the client does not read, gRPC flow control blocks the send, so the daemon stops reading the exec stdout, which fills the PTY and blocks the command. Memory does not grow without bound, so no output buffer size is configured. When the client is slow to send input, the daemon stops reading the stream. A message larger than the configured maximum ends the stream with `InvalidArgument`. Terminal content is never logged.

`CRITICAL` pressure closes new job admission (FR-104) and does not stop background services. A terminal is not a job. This ADR does not add a pressure refusal for terminals.

## Lifecycle

| Event | Behaviour |
| --- | --- |
| Environment stop | New terminals are refused once desired state is not `RUNNING`. After the stop request is committed, `aicd` cancels open terminal streams for that environment, which closes exec stdin. Wrappers hang up. FR-27 job cancellation and container stop stay in their current order. Container stop still kills any leftover process. Observed `STOPPED` still requires runtime inspection. |
| Recreate | The old container is removed. Terminals die with it. The new generation starts with no terminal. |
| Delete | Same as stop, then remove. Terminals are not a reason to keep the container. |
| Maintenance barrier close | Opening a terminal is refused with the maintenance error. ADR-0015 already requires environments to be stopped before export. An open stream on a still-running environment is not a substitute for that stop. |
| Backup | Quiet still means every environment is stopped or absent, and no container is running. A leftover terminal process would keep a container running and fail the quiet check. |
| `aicd` restart | Exec connections drop. Wrappers are expected to see stdin EOF and exit. Sessions are not restored. This EOF is inferred and must be gated. |
| Container restart | Workload `RestartPolicy` is disabled. A later start of a stopped generation does not revive a terminal. Processes died with the container. |

A terminal is refused unless desired state is `RUNNING`, observed state is `RUNNING`, the latest runtime has a container id, and inspect reports that container running. `UNKNOWN` or `ERROR` refuses the open. The caller names project id and environment name. The broker resolves the container id from trusted metadata.

## FR-13 and storage

A terminal does not occupy the managed-job slot. A job in `PENDING`, `STARTING`, `RUNNING`, or `CANCELING` does not refuse a terminal. A terminal does not refuse a job. There is still no job queue.

The terminal shares the environment's mounts, network, and budget. It does not create a `StorageBinding`. FR-35 and FR-36 stay environment rules. `ARCHITECTURE.MD` already records that terminals, services, and the single managed job can race on files. This ADR does not add file locking. An exclusive writer remains exclusive among environments and generations, not among processes inside one environment.

## Stream contract

`proto/api/v1/terminal.proto` defines `TerminalService` with one bidirectional stream, `Session`.

The first client message must be `open`. It carries `project_id`, environment `name`, optional `argv`, optional `rows` and `cols`, and optional `term`. Empty `argv` means `/bin/sh`. Later client messages are `input` or `resize`. A second `open` is invalid.

The server sends `output` bytes and a final `exit` with `exit_code` and `term_signal`. Wrapper stderr is not copied into `output` and is not logged. It is read with a bound and used only to tell a wrapper start failure from a command exit. The daemon never sends an exit that inspect did not observe as finished. Inspect errors and `Running: true` return an error status. The exit is sent only after the output pump has ended. A client half-close sends the end-of-input frame and keeps forwarding output until it ends. The exec stdin stays open. A cancelled stream closes the whole connection. `rows` and `cols` must be in `1..65535` on open and on resize.

The caller cannot choose a user, a uid, a gid, a container id, a working directory, or environment variables, except optional `TERM`. `TERM` is allowed because interactive programs use it to select terminal capabilities. A `TERM` value must match `^[A-Za-z0-9._+-]{1,64}$`. Any other value is `InvalidArgument`.

The public API does not carry launcher frames.

### First-message validation

- Missing first message, or a first message that is not `open`: `InvalidArgument`.
- Empty `project_id` or `name`: `InvalidArgument`.
- `TERM` present and not matching the pattern: `InvalidArgument`.
- Environment not found: `NotFound`.
- Barrier closed or restore pending: `FailedPrecondition` with the maintenance error.
- Desired or observed state not `RUNNING`, or container not running: `FailedPrecondition`.
- Concurrent cap reached: `ResourceExhausted`.
- Exec or wrapper start failure: `FailedPrecondition` or `Internal`, without retry.

### Errors on the stream

After a successful open, a protocol error ends the stream. The daemon closes the exec connection so the wrapper hangs up. It does not start a replacement exec.

Daemon shutdown closes every API connection at once and waits for the handlers to return. A graceful stop would wait for a terminal client that has stopped reading, and this ADR adds no timeout. The cost: another `aic` command in flight at that moment can lose its reply. Its idempotency key makes the retry safe.

## Alternatives rejected

| Alternative | Reason |
| --- | --- |
| PID 1 owns the terminal | Changes the launcher protocol and puts terminal traffic on the job control channel. D1 rejected this. |
| `docker exec -t` | Measured: killing the client leaves the shell and its command alive. D2 requires the session to end. |
| Keep the session alive and reconnect | Needs session records, a timeout, and a reattach protocol. Out of scope. `ARCHITECTURE.MD` reconnect stays closed by D2: there is no reconnect. |
| Durable operation row per terminal | Nothing to reconcile after a crash. A retry would start a second shell. |
| Terminal occupies the job slot | Contradicts FR-13. |
| Per-terminal cgroup | Per-job cgroups remain deferred. Terminals share the environment budget. |
| Literal parent-chain skip through PID 1 | Would hide every escaped job process. Unsafe. |
| Wrapper runs as root and drops privileges | Wrapper would start capable and could read `/run/aic-launcher`. See Privileges. |
| Caller-supplied environment map | Would let the caller inject variables the platform did not authorise. Only `TERM` is justified. |
| Compiled defaults for grace, cap, or message size | Missing configuration refuses start. Lab fixtures are not compiled in. |

## Consequences

**Benefits.** FR-05 gains a concrete session. Jobs keep the ADR-0006 path. Disconnect ends the shell without a Docker TTY. Job cancel can ignore a live terminal's children.

**Costs.** `docker exec` becomes a second broker entry into the workload, limited to this wrapper. Same-UID processes can signal the wrapper. A killed wrapper can leave orphans that block `CANCELED` until they exit or the container stops. Grace, cap, and message size become required daemon flags. Existing suites that start `aicd` must pass those flags through `lab/pool-args.sh`.

**Not claimed.** Hostile-code isolation. Reconnect. Survival of a terminal across `aicd` restart, environment stop, or container replacement. A passed qualification gate.

## Requirement text to apply after M9

Do not edit `REQUIREMENTS.MD`, `ARCHITECTURE.MD`, `AGENTS.md`, or the roadmap until M9 closes. Apply this text then.

FR-05 stays. Add after it, or as a note on FR-05:

> An interactive terminal is a session in a running environment. It is not a managed job. The first stream message opens the session. Disconnect ends the session and kills its processes. The end of piped input is not a disconnect. There is no reconnect. Opening a terminal creates no operation row and is never retried. The caller cannot choose the user, the container, or any environment variable except `TERM`. Hangup grace, the per-environment terminal cap, and the maximum message size are required daemon configuration. Lab fixtures are 5 seconds, 4, and 65536 bytes. Those values are not compiled defaults.

FR-13 stays. Interactive shell processes remain distinct from the managed-job slot.

`ARCHITECTURE.MD` "Terminal session reconnect behavior" becomes: there is no reconnect. Disconnect ends the session.

## Follow-up

The VM gates in the lane plan must run. A result file under `docs/qualification/` is the only record that a gate passed. No such file exists for this ADR. Requirement rows change only after rebase onto the closed M9 commit, and lane C owns the shared status text.
