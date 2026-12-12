# Pending work after the M7 close

> **For agentic workers:** This is a sequencing plan, not one implementation. Do not start a later track because an earlier track passed. Tracks B and C stop until the decision named in that track is written into the ADR. Do not invent a number, a port range, a drain deadline, a probe match level, or an ICMP allow-list from a lab observation.

**Goal:** Finish the evidence and decisions that `docs/qualification/m7-2026-12-12.md` left open, without treating VG-05 or the VG-06 drift window as passed.

**Architecture:** M7 stays the recorded guest checks at commit `90c6116`. New lab evidence gets a new file under `docs/qualification/`. A behavior change updates `REQUIREMENTS.MD` and the ADR in the same change as the code. The development host is not the place for nftables, a reboot, or a spoof test. Those run on the vagrant guest `aic-lab` only.

**Tech stack:** Go orchestration, nftables 1.0.9 on the guest, Docker 29.9.3, the existing `test/qualification/m7.sh` runner.

**Do not push** unless the user asks in that message.

---

## What is already done

`docs/qualification/m7-2026-12-12.md` records a clean-tree pass of the guest script. VG-01 through VG-04 and the VG-06 checks that script runs are accepted only for the lines in that file. M8 has no code.

## How to read the tracks

| Track | Starts when | Produces |
| --- | --- | --- |
| A. Lab evidence for behavior the ADR already states | Now | A new qualification file. No compiler change unless the experiment fails closed and the fix is the existing rule. |
| B. Decisions the ADR says are missing | A person writes the decision | An ADR amendment. No implementation in the same breath as guessing the number. |
| C. Later milestones | After the decision that blocks them | Their own plan. Not this file. |

---

## Track A — lab evidence, no new policy

Run each experiment on `aic-lab` (`/home/vansh5632/aic/lab`, `vagrant ssh`). Refuse to run it if `hostname` is not `aic-lab`. Never reboot the development host. Never apply nftables on the development host.

Each experiment writes a **new** file `docs/qualification/m7-<name>-<date>.md`. Do not edit `docs/qualification/m7-2026-12-12.md` to add a pass. The new file names the commit, says whether the worktree was clean, and copies the guest kernel, Docker, systemd, nftables, and iptables versions. A failed or incomplete experiment is recorded as not accepted.

### A1. Host reboot and Docker socket ordering

The guest unit already orders `aic-fw.service` before `docker.service` and sets `Requires=aic-fw.service` (`lab/provision.sh`). The recorded M7 run installed the boot guard in a running guest. It did not reboot.

- [ ] Confirm on the guest, before the reboot: `systemctl is-enabled aic-fw`, `systemctl show docker.service -p Requires -p After`, and `nft list table inet aic_boot` plus `nft list table bridge aic_boot_br`.
- [ ] Reboot only the lab VM: from `/home/vansh5632/aic/lab`, `vagrant reload`.
- [ ] After the guest is back, and before any managed network is created: the boot tables exist, `docker.service` is active, and a failed `boot.nft` would have left Docker inactive. Record the commands and the output.
- [ ] The continuous-packet claim is separate. A table that exists after boot is not proof that no denied packet was forwarded during the window. State that distinction in the file. Accept the continuous-packet claim only if a sender covers the boot window and the boot drop counter moves while delivery does not happen. If that sender cannot be shown, write "host reboot ordering of the unit was observed; the continuous-packet property was not shown."

Pass does not accept the drift window.

### A2. Unplanned interface reuse

ADR-0008 section 18.3: an accept matches the current interface index, source MAC, and IPv4. A later device that reuses the name gets a new index, so the old accept does not match. The M7 script dropped an unknown veth. It did not remove a live veth and reuse the name.

- [ ] On an authorized workload, record the veth name, ifindex, MAC, IPv4, and the endpoint accept comment in `nft list ruleset`.
- [ ] Remove that veth without a platform policy rewrite. Create a successor device that reuses the name. Record whether the kernel also reused the ifindex.
- [ ] Send the same class of packet the old accept would have allowed. Pass only if that packet is dropped (counter movement on the bridge forward or spoof drop) and is not delivered. An old accept that matches the new device is a failure.
- [ ] Do not widen the accept, and do not delete the index check, to make the packet pass.

### A3. Embedded DNS on `INTERNET_ENABLED`

The internal-network lookup check passed: a unique name did not leave the host, including a forwarded query. The open item is the internet-enabled resolver.

- [ ] Copy the unique-qname and uplink capture method in `test/qualification/m7/gates.sh`. Run it from an `INTERNET_ENABLED` attachment that is already `AUTHORIZED`. Do not submit the job while authorization is `PENDING`.
- [ ] Pass only if every forwarded query goes to `APPROVED_RESOLVER` from `lab/m7-network.env` (`192.168.121.1`) on port 53, or no query is forwarded. Any other destination is a failure.
- [ ] On failure, record it and stop. Do not add an accept, and do not point the workload at a different resolver, to make the capture clean.

### A4. Confirm the ICMP deny

Section 18 already denies external ICMP and refuses a type list. There is nothing to build.

- [ ] From an authorized `INTERNET_ENABLED` workload, send an echo request to a public address. Pass if it is not answered and the platform drop counts it. Record the result as "external ICMP stayed denied."
- [ ] Do not add an ICMP accept of any type.

### A5. Job launch must not stick in `STARTING` when the network is not ready

`internal/journal/converge.go` `launch` calls `ensureAttempt` (around line 811) before `NetworkAdmit` (around line 841). `ensureAttempt` moves the job to `STARTING`. If `NetworkAdmit` returns false, `launch` returns nil and the job stays `STARTING`, which holds the one environment slot. The M7 gate avoided this by refusing to submit until the attachment was `AUTHORIZED`. The product path still has the hole.

This fix does not close a gate and does not change the firewall.

- [x] Add a test under `internal/journal/` whose name cites FR-13. A job submitted while `NetworkAdmit` returns false stays `PENDING`. It does not become `STARTING`. A later pass where `NetworkAdmit` returns true may call `Launch` once.
- [x] Move the `NetworkAdmit` check to before `ensureAttempt`. On `false`, return without creating the attempt.
- [x] Run `CGO_ENABLED=1 go test ./internal/journal/ -count=1`.

---

## Track B — decisions recorded on 2026-12-12

The choices are in ADR-0008 section 18.6, ADR-0002 step 1, and FR-85. They are not a passing measurement. Do not copy a later lab observation back over these numbers.

| Decision | Recorded value |
| --- | --- |
| Detection | 10 seconds after the unauthorized change |
| Containment | 15 seconds after that same change, with a kernel-verified drop and quarantine `ENFORCED` |
| Recovery | 60 seconds after containment: verified restoration, or continued quarantine. Admission stays closed until restoration is verified. |
| Triggers | Firewall rule deletion or replacement, and bridge replacement. Separate tests. |
| Probe match | Lab fixture `PROBE_LEVEL=2` for `/aic.slice/aic-probe.service`. `pool-args.sh` does not pass it. Not compiled. |
| Port pool and drain | Required operator configuration. Lab fixture 20000–29999 and 10 seconds. Not compiled. |
| Shutdown | The drain is ADR-0002 step 1, before job cancellation. |

The lab reconcile period remains 30 seconds. That period does not meet the 10-second detection limit. M8 is not started. VG-05 has not been run. The drift measurement has not been run.

---

## Track C — do not start from this plan

| Item | Why it waits |
| --- | --- |
| M8 / VG-05, `cmd/aic-gateway` | The port pool and drain deadline are decided. The gateway is still unbuilt, and it needs its own plan. |
| A second firewall backend (`DOCKER-USER` only, or Docker's native nftables) | The current backend is the one the M7 record ran. A second backend waits until a qualification gate rejects this one and an ADR says so. |
| Live `INTERNET_ENABLED` to `INTERNAL` | Section 17: unproven live restriction is quarantine and recreate. `docker network update --internal` is not a flag. Do not build a live update. |
| An ICMP type allow-list | Section 18 denies external ICMP. A1–A4 may confirm the drop. They do not add types. |
| M9 backup and restore | Its own plan, after M8. |
| Certificate renewal, terminal reconnect, heartbeat timing, log retention | Open decisions in the roadmap. They block those features, not the tracks above. |
| Compiling an M6 pool size, `memory.low`, `cpu.weight`, or a PSI threshold | Still forbidden. Lab fixtures stay fixtures. |

---

## Suggested order

1. A5, on the development host. It is a unit test and a small control-flow move. It does not touch the guest.
2. A3, then A4, then A2, on `aic-lab`. They do not reboot the guest.
3. A1 last among the lab tracks, because it reboots the VM.
4. The drift measurement and the level 2 probe match are lab runs against the recorded limits. They do not change those limits.
5. M8 gets its own plan. The port pool and drain deadline are already decided. The gateway is not built.

## Records

- Accepted M7 checks: `docs/qualification/m7-2026-12-12.md`
- Behavior contract: `docs/adr/0008-networking-service-exposure-and-resource-management.md` section 18
- Open blockers: `docs/implementation-roadmap.md`, "Open items that block specific milestones"
- Guest runner: `test/qualification/m7.sh` and `test/qualification/m7/gates.sh`
