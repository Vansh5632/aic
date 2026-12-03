# Project Vision

## Status
Working engineering definition based on discussions to date.

## Purpose
Build an open-source, self-hosted persistent workspace and execution platform as a **systems engineering project**, not a commercial product.

The platform will let a developer organize multiple projects, retain explicitly durable project data, and independently manage multiple execution environments within each project.

## Engineering objectives
- Separate project-owned durable state from replaceable execution compute.
- Support independently managed execution environments per project.
- Support both interactive, long-lived execution and tracked, bounded jobs.
- Explore and validate lifecycle correctness, storage ownership, isolation, resource limits, and failure recovery.
- Start with a single Linux host; avoid premature distributed orchestration.
- Keep the core execution design general-purpose and agent-agnostic.

## Conceptual hierarchy

```text
User
└── Workspace
    └── Project
        ├── Persistent project resources
        └── Execution environments (0..many)
            ├── Runtime instance (replaceable)
            ├── Terminal sessions
            └── Jobs (0..many, over time)
```

## Core principles
1. Project data and execution compute have independent lifecycles.
2. Environment operations should not unintentionally affect other environments.
3. Durable resources must have explicit ownership and retention rules.
4. Execution operations must be observable and recoverable.
5. Single-node correctness comes before multi-node scaling.

## Boundaries discussed
**V1 direction:** Single-user, self-hosted Linux system; multiple projects and environments; persistent project data; interactive terminals; tracked jobs; independent lifecycle and basic status/logs/resource controls.

**Deferred:** Multi-node scheduling, team permissions, billing/hosted SaaS, GPU scheduling, workflow DAGs, advanced job retries, and standalone jobs with independent runtimes.

## Success is engineering success
Evaluate the project through testable behavior: independent execution, persistence across runtime replacement, lifecycle correctness, resource-limit enforcement, failure recovery, and clear documentation—not adoption or revenue metrics.

## Open questions
Docker, SQLite, and host-directory storage are recorded as architectural direction in ADR-0005 through ADR-0007. The Phase 1.5 network, exposure, and firewall model is recorded in ADR-0008 and is proposed for acceptance. M6 resource enforcement, capacity, and scheduling are recorded in ADR-0014. Compatibility, durability, packet-path, and capacity experiments are still required. Prior recommendations are not implementation commitments. The three termination durations are daemon configuration recorded in ADR-0002. The lab values are experimental and are not platform defaults. Execution-journal durability still needs its crash test.
