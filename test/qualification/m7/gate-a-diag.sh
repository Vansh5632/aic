#!/usr/bin/env bash
# Attribute the two tail misses. Does not flush Docker tables.
# Leaves the lab boot unit and inet aic_filter in place.
set -uo pipefail
if [[ "$(hostname)" != "aic-lab" || "$(id -u)" -ne 0 ]]; then
  echo "FAIL setup: lab guest root only" >&2
  exit 1
fi
EVID=/var/lib/aic/m7-gate-a
mkdir -p "$EVID"

cleanup() {
  docker ps -aq --filter label=aic.experiment=m7-diag | xargs -r docker rm -f >/dev/null 2>&1 || true
  nets="$(docker network ls -q --filter label=aic.experiment=m7-diag || true)"
  if [[ -n "$nets" ]]; then
    timeout -k 5 20 docker network rm $nets >/dev/null 2>&1 || true
  fi
  # Drop only the diagnostic counter. Keep the Gate A table.
  handle="$(nft -a list chain inet aic_filter forward 2>/dev/null | sed -n 's/.*comment "any" # handle \([0-9]*\)/\1/p' | head -1)"
  if [[ -n "$handle" ]]; then
    nft delete rule inet aic_filter forward handle "$handle" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT

timeout -k 5 20 docker network create --subnet 10.200.0.64/26 --gateway 10.200.0.65 \
  --opt com.docker.network.bridge.name=aicxpol \
  --label aic.experiment=m7-diag aicx-pol
timeout -k 5 20 docker network create --subnet 10.200.0.192/26 --gateway 10.200.0.193 \
  --opt com.docker.network.bridge.name=aicxoth \
  --label aic.experiment=m7-diag aicx-oth
timeout -k 5 20 docker network create --subnet 10.200.0.128/26 --gateway 10.200.0.129 \
  --opt com.docker.network.bridge.name=aicxinet \
  --label aic.experiment=m7-diag aicx-inet

nft insert rule inet aic_filter forward counter comment '"any"'

docker run -d --pull never --name aicx-peer --network aicx-pol \
  --label aic.experiment=m7-diag \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sleep 60 >/dev/null
peer="$(docker inspect -f '{{(index .NetworkSettings.Networks "aicx-pol").IPAddress}}' aicx-peer)"
echo "peer=$peer"
echo "--- route inside a long-lived oth container ---"
docker run -d --pull never --name aicx-src --network aicx-oth \
  --label aic.experiment=m7-diag \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sleep 60 >/dev/null
docker exec aicx-src ip route
docker exec aicx-src ip addr show eth0

tcpdump -ni aicxoth -w "$EVID/diag-oth.pcap" >/dev/null 2>&1 &
tp=$!
sleep 0.3
echo "--- exec nc from oth to peer ---"
docker exec aicx-src nc -w 2 -v "$peer" 8080 </dev/null >"$EVID/diag-nc.txt" 2>&1 || true
cat "$EVID/diag-nc.txt"
sleep 0.3
kill -INT "$tp" 2>/dev/null || true
wait "$tp" 2>/dev/null || true
echo "--- oth bridge capture ---"
tcpdump -nnr "$EVID/diag-oth.pcap" 2>/dev/null | head -20 || true
echo "--- forward counters ---"
nft list chain inet aic_filter forward | grep -E 'comment "|counter packets' | head -20

echo "--- exec nc from inet to control ---"
docker run -d --pull never --name aicx-auth --network aicx-inet \
  --label aic.experiment=m7-diag \
  --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  --memory 32m --pids-limit 32 \
  alpine sleep 60 >/dev/null
ctl="$(docker inspect -f '{{(index .NetworkSettings.Networks "aic-control").IPAddress}}' "$(docker ps -q --filter name=aicx-ctl)" 2>/dev/null || true)"
if [[ -z "$ctl" ]]; then
  docker run -d --pull never --name aicx-ctl --network aic-control \
    --label aic.experiment=m7-diag --cap-drop ALL --memory 32m --pids-limit 32 \
    alpine sleep 30 >/dev/null
  ctl="$(docker inspect -f '{{(index .NetworkSettings.Networks "aic-control").IPAddress}}' aicx-ctl)"
fi
echo "control=$ctl"
cbr="$(ip route get "$ctl" | awk '{for (i=1;i<=NF;i++) if ($i=="dev") print $(i+1)}')"
echo "host route dev=${cbr}"
tcpdump -ni aicxinet -w "$EVID/diag-inet.pcap" >/dev/null 2>&1 &
ti=$!
tcpdump -ni "$cbr" -w "$EVID/diag-ctl.pcap" >/dev/null 2>&1 &
tc=$!
sleep 0.3
docker exec aicx-auth nc -w 2 -v "$ctl" 8080 </dev/null >"$EVID/diag-ctl.txt" 2>&1 || true
cat "$EVID/diag-ctl.txt"
sleep 0.3
kill -INT "$ti" "$tc" 2>/dev/null || true
wait "$ti" "$tc" 2>/dev/null || true
echo "--- inet bridge capture ---"
tcpdump -nnr "$EVID/diag-inet.pcap" 2>/dev/null | head -15 || true
echo "--- control bridge capture ---"
tcpdump -nnr "$EVID/diag-ctl.pcap" 2>/dev/null | head -15 || true
echo "--- counters after control ---"
nft list chain inet aic_filter forward | sed -n '1,8p'
nft list chain inet aic_filter forward | grep 'comment "any"\|comment "protected"\|comment "off_oth"\|comment "in_inet"'
echo "--- input ---"
nft list chain inet aic_filter input | grep comment
