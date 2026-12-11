# M7 implementation contract

Status: ADR-0008 section 18 is the M7 decision record as of 2026-12-11. This file keeps the Gate A and Gate A2 observations. It does not accept a firewall backend, and it does not accept VG-01 through VG-04 or VG-06. Where this file says a TCP probe writes `REACHABLE`, or that external ICMP has a bounded allow-list, section 18 supersedes that sentence. External ICMP is denied. A current endpoint's probe result is `UNKNOWN`, `READY`, or `UNHEALTHY`.

The evidence is [`docs/qualification/m7-gate-a-2026-12-10.md`](qualification/m7-gate-a-2026-12-10.md) and [`docs/qualification/m7-gate-a2-2026-12-11.md`](qualification/m7-gate-a2-2026-12-11.md). ADR-0008 section 17 is the decision record. ADR-0014 is unchanged.

## What is already specified

These items match the repository. They are not new inventions.

**Ownership.** `NetworkResource`, `NetworkBinding`, `NetworkInstance`, and `NetworkAttachment` stay the ADR-0008 entities. A private network has one bound environment. A shared network has multiple explicit bindings in the same project. Same-project ownership is a composite foreign key, on the pattern of `migrations/004_m5.sql`, when the tables are added. There is no network table in migrations `001` through `006`.

**Offline.** A connected environment is not the default for an environment that is already offline. `internal/broker/runtime.go` sets the workload `NetworkMode` to `none`. The sidecar joins the control network. That split stays. An existing offline environment is not converted by silence.

**Broker.** `internal/broker` remains the only package that opens the Docker client. Membership is set when the container is created. Nothing starts on a default network and moves later.

**Journal.** External effects keep the ADR-0011 order: commit the intent, perform the effect with no database transaction held open, inspect, record the observation. A missing observation is not proof that the effect did not happen. Create and delete are not retried blindly. The journal states in `internal/lifecycle` are `PENDING`, `EXECUTING`, `UNCERTAIN`, `SUCCEEDED`, `FAILED`, and `ABORTED`. Withdrawal from `EXECUTING` is rejected.

**Lifecycle names.** The handoff words are not a second state machine.

| Handoff word | Existing record |
| --- | --- |
| RESERVED | Network `ALLOCATING`, subnet `RESERVED` |
| CREATING | Network `PROVISIONING` while the journal operation is `EXECUTING` |
| ACTIVE | Network `READY` after the policy check |
| DELETING | `DELETE_REQUESTED`, then `DELETING` |
| DELETED | `DELETED` |
| LOST | Not a network state. A missing bridge is `RECOVERY_REQUIRED` or `DEGRADED`, and the operation is `UNCERTAIN` until inspection. Job `LOST` is a different machine. |

Quarantine is a protective condition. It is not added to the network enum. Attachment states stay `PREPARING`, `CREATING_RUNTIME`, `VERIFYING`, `ATTACHED`, `DETACHING`, `DETACHED_VERIFIED`, and `UNKNOWN`.

**Alias grammar.** ADR-0008 section 5 stands: a lowercase DNS label, 1–63 characters, starting with a letter and ending alphanumeric. Rejected names are `localhost`, `host`, `gateway`, `docker`, `broker`, `supervisor`, `control-plane`, and the prefix `platform-`. Docker container names, hostnames, and short IDs count. One alias per connected environment, unique inside the logical network, reserved while the environment is stopped. Several declared ports may share that alias. DNS publication does not mean the process is ready.

**Service observations.** The states stay `UNBOUND`, `STOPPED`, `STARTING`, `REACHABLE`, `READY`, `UNHEALTHY`, and `UNKNOWN`. Container `RUNNING` is not one of them.

**Launcher.** `on_launch` in `launcher/src/runtime.rs` spawns the attempt when the slot accepts it. The admission check stays on the broker side, before `Launch` is sent. The launcher protocol does not change.

## Operator configuration

These values are configuration. None of them is compiled into the daemon.

| Item | Rule |
| --- | --- |
| Address pool | Operator CIDR. The allocator checks real interval overlap, not string equality. `0.0.0.0/0` is not a conflict. Host addresses, non-default routes, Docker networks, existing reservations, and the control subnet are conflicts. The control subnet is read from the live Docker network. On this guest it was `172.19.0.0/16`. |
| Subnet prefix | Per pool, longer than the pool, aligned, and with room for the network, gateway, and broadcast addresses. `/26` and `10.200.0.0/16` are lab illustrations. |
| Exhaustion | Reject. No automatic pool growth and no in-place resize. |
| Release | Only after the old bridge, endpoints, policy, and stale permissions are verified gone. A missing bridge is not that proof. |
| Probe interval, timeout, failure threshold | Operator values. A lab starting point of 10 seconds, 2 seconds, and 3 failures is not a default. |
| Reconcile period | A 30 second starting hypothesis is not a default. |
| Hook priority and table names | Operator strings. Gate A2 counted inter-bridge SYNs on bridge prerouting. `inet` filter forward did not. The strings are not compiled. |
| Approved resolver | Operator address. On this guest a cold unique name went only to `192.168.121.1:53`. |
| Probe identity | `cgroupv2`, the identity a workload cannot forge. `SO_MARK` is not the selected credential. |
| Network remove timeout | Operator duration. The Docker client is bounded by it. |

Probe results follow ADR-0008 section 18. The earlier draft that stored a TCP handshake as `REACHABLE` and an HTTP success as `READY` is not the probe contract.

- A current endpoint starts at `UNKNOWN` with both streaks clear.
- A TCP handshake and a configured HTTP success are both valid successes. `READY` requires the operator success threshold. `UNHEALTHY` requires the operator failure threshold. Below the threshold, the previous state remains while it is fresh.
- An observation older than the operator freshness limit, or tied to the wrong generation, is `UNKNOWN` and cannot stay `READY`.
- An inconclusive probe clears both streaks and is `UNKNOWN`.
- Results for a replaced generation or a replaced definition are discarded.
- `OFFLINE` has no network probe. A probe does not restart a process, withdraw DNS, balance traffic, or quarantine a network.

ICMP types, direction, and rate limits are not an allow-list. Gate A2 counted echo-request only. External ICMP is denied. Do not invent the other types in code.

Probe identity is `cgroupv2`. The worker refuses to dial when its cgroup does not match the configured probe cgroup. Conntrack keying is the early drop before Docker's established accept. A `ct zone` mark was observed and is not required.

The bridge-family hook is the configured placement for inter-bridge and control-network drops. Membership is still set when the container is created. The launch path does not send `Launch` until the attachment is `ATTACHED` and the policy instance is verified. Offline, with no workload binding, stays Docker `none` and stays admitted. A verification failure keeps the runtime refused.

## Measured behavior, not accepted constants

Pinned guest: kernel `6.8.0-64-generic`, Docker 29.9.3 with firewall backend `iptables` and live restore off, systemd 255.4, nftables 1.0.9, iptables 1.8.10 (`nf_tables`). `br_netfilter` was not loaded. `ip6tables` FORWARD policy was ACCEPT.

**Early drop.** An `inet` filter hook at priority `filter - 10` with policy accept still let packets reach Docker's later FORWARD chain. A drop in that earlier hook was terminal: Docker's `DOCKER-CT` established-accept did not count the dropped packets. On nftables 1.0.9 the `comment` statement has to be the last statement in a rule. That priority and the names `inet aic_filter` and `bridge aic_guard` are observations. They are not compiled defaults.

**What the inet forward hook did not see.** A cross-bridge SYN was on the source bridge, addressed to the bridge MAC, and did not appear as IPv4 on the destination bridge. A counter inserted at the head of the inet filter forward chain stayed at zero for that capture. A later attempt to the control network was counted in prerouting at priority raw (4 packets) and was not delivered to the control bridge. The platform rule that is supposed to drop inter-bridge traffic is not yet shown to be the rule that stopped it. An unassigned address in another experiment subnet (`10.200.0.200`) did increment the protected forward counter, and the other bridge's gateway address (`10.200.0.193`, which is a host address) incremented the input drop. Those two paths are not the same as a live peer on another bridge.

**DNS.** Docker's `--internal` network produced no DNS packet on `eth0`. The same query on a bridge that was not Docker-internal, with only the nft forward drops, produced A and AAAA queries from `192.168.121.3` to `192.168.121.1` port 53. `INTERNAL` on this Docker therefore includes the create-time internal flag. `docker network update --internal` is not a flag. Live conversion of that flag is unavailable. Direct DNS to `1.1.1.1` from an authorized endpoint was dropped. Embedded-DNS forwarding for `INTERNET_ENABLED` was not shown; the capture was empty and may have been a cache.

**Connection tracking.** Deleting the authorized address stopped a later TCP/80 transfer while an ESTABLISHED entry for the old flow was still visible. The early drop won without `conntrack -D`. The production key for a flow, and how a reused address is kept from inheriting state, is still open. The observation says a missing element plus an earlier drop was enough for that one flow. It does not define the zone scheme.

**Boot fixture.** A lab unit with `Before=docker.service` finished at 18:05:34Z and `docker.service` started at 18:05:36Z on the reboot of 2026-12-10. `inet aic_filter` was present after Docker finished initializing. The unit did not load `bridge aic_guard`. No capture covered the interval before the unit ran. That is not a claim of protection from power-on, and it is not the production boot design.

**Other observations that implementation has to respect.**

- Docker created `192.168.121.0/26` on a host whose LAN route is `192.168.121.0/24`. The platform rejects that before calling Docker. Removing that network stalled the client.
- Docker rejected a second bridge on `10.200.0.64/26` with an overlap error. The platform still checks the interval itself.
- Docker embedded DNS returned two addresses for one alias while two containers were alive. Uniqueness is a SQLite constraint.
- A second container started with the retired address stayed unauthorized after the set element was removed.
- `CAP_NET_ADMIN` dropped: `ip link add` returned operation not permitted.
- A bridge-family rule on `meta ibrname` counted one frame whose source address was not the endpoint address. IPv6 from a container with `NET_RAW` and no IPv6 route sent no frame. IPv6 deny is not qualified, and the host `ip6tables` FORWARD policy stays ACCEPT.
- A host TCP connection with socket mark `0x414943` reached a workload. An unmarked connection to the same port did not. Host root can set the mark. It is not an accepted probe credential.
- The launcher has no check that waits for that policy before `spawn_attempt`.

## Not in this contract

Host port publishing, `aic-gateway`, M8, IPv6 connectivity, a custom resolver, a service mesh, and any change to ADR-0014 scheduling or resource numbers.

`internal/network` and `cmd/aic-fw` follow this contract. Hook names, the prefix, the probe period, the reconcile period, and the resolver stay operator configuration. M8, host port publishing, and `aic-gateway` stay out. A dirty worktree does not close M7.
