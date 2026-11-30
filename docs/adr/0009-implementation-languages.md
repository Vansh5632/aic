# ADR-0009: Implementation Languages

- **Status:** Proposed
- **Date:** 2026-11-27
- **Scope:** Languages for the V1 programs in this repository
- **Related:** ADR-0006 (Secure Job Launching and Process Control), `docs/implementation-roadmap.md`

## Context

`ARCHITECTURE.MD` left the implementation language open. The roadmap has been building M0 with Go for the host programs and Rust for `aic-launcher`. M1 and later milestones need that selection recorded so new code does not reopen it.

The launcher is PID 1 inside workload images the platform does not build. It must reap every child, own all waiting, place a job in its own process group, use pidfds, drop credentials, and close control descriptors in the child. It is mounted read-only into images that may have no libc, so the binary has to be static.

The host programs create containers, demultiplex Docker Attach frames, talk to systemd, apply nftables, and serve gRPC. Docker, containerd, and runc are written in Go, and the Docker client's stdout/stderr demultiplexer is Go.

## Alternatives considered

1. **Go for every program, including the launcher.** One toolchain. The launcher would carry a garbage-collected runtime that also waits, inside PID 1.
2. **Rust for every program.** One toolchain. The host would reimplement the Docker client's Attach demultiplexing and use less mature systemd and nftables libraries.
3. **Go for orchestration and infrastructure, Rust for the launcher.** Two toolchains. Each program uses the language that matches its constraints.

## Decision

Choose **Option 3**. This ADR proposes that selection.

- Go is the language for `aicd`, `aic`, `aic-sidecar`, `aic-gateway`, and `aic-fw`, and for the `internal/` packages they compose.
- Rust is the language for `launcher/` (`aic-launcher`) only.
- The launcher build is a static `x86_64-unknown-linux-musl` binary. Its code is synchronous and links no async runtime. `aarch64-unknown-linux-musl` is added only if an arm64 host is in scope.
- CGO is allowed in `aicd` only, because of `mattn/go-sqlite3`. Sidecar and gateway builds keep `CGO_ENABLED=0`.
- Protocol Buffers under `proto/` are the shared schema source. Go and Rust generate from them. Hand-copied message structs are rejected.

M0 already followed this selection. Accepting this ADR records it. It does not pass any verification gate in ADR-0006, ADR-0007, or ADR-0008.

## Consequences

**Benefits:** the launcher can make the PID 1 system calls directly and run in images without libc. The host keeps the Docker, systemd, nftables, and gRPC libraries those programs already depend on.

**Costs:** two toolchains, two generated bindings for each shared schema, and a workspace that must test both.

## Follow-up

This ADR is proposed. Code in M1 follows it. A later edit may mark it accepted without changing the selection.
