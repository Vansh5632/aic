# Ashlar · `aic`

**Ashlar** runs jobs on a single Linux host. A project keeps its durable data when you replace an environment’s runtime. Each job is one tracked, bounded command inside an environment.

## How a job runs

```mermaid
flowchart TD
    CLI["aic job run"] -->|Unix socket| API["aicd · Submit"]
    API --> Admission["Admission reserves the job slot"]
    Admission --> DB[("SQLite · pending job")]
    DB --> Journal["Journal reconciles the environment"]
    Journal -->|Docker Attach| Launcher["aic-launcher · workload PID 1"]
    Launcher -->|Attempt observation| Journal
    Journal -->|Job status| DB
```

The CLI prints the job ID after submission. Use `aic job get ID` to check its status.

## Where to start

| Follow | Source |
| --- | --- |
| Job submission | [CLI](cmd/aic/runtime.go) → [gRPC handler](internal/api/runtime.go) → [Admission](internal/admission/admission.go) |
| Execution and recovery | [Lifecycle rules](internal/lifecycle/runtime.go) · [Journal](internal/journal/converge.go) · [Launcher](launcher/src/runtime.rs) |
| Project storage | [Bindings](internal/storage/bindings.go) · [Mount verification](internal/storage/mounts.go) |
| Networking | [Firewall policy](internal/network/policy.go) · [Gateway](internal/gateway/service.go) |
| Backup and restore | [Export](internal/backup/export.go) · [Offline restore](internal/backup/restore.go) |

## Project reference

[Requirements](REQUIREMENTS.MD) · [Architecture](ARCHITECTURE.MD) · [Decision records](docs/adr/) · [Implementation roadmap](docs/implementation-roadmap.md)

Run `make test` for protobuf lint, Go and Rust tests, and static-link checks. Milestone completion requires a recorded gate run in [qualification records](docs/qualification/).
