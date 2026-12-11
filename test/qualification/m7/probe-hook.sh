#!/usr/bin/env bash
# One-shot guest probe: does an earlier nft base-chain policy accept
# stop Docker's filter hook from seeing forwarded packets?
set -euo pipefail
if [[ "$(hostname)" != "aic-lab" ]]; then
  echo "refuse: this probe runs only on the lab guest" >&2
  exit 1
fi

sudo nft delete table inet aic_probe 2>/dev/null || true
docker rm -f aicx-probe >/dev/null 2>&1 || true
docker network rm aicx-probe >/dev/null 2>&1 || true

forward_packets() {
  sudo nft list chain ip filter FORWARD | sed -n 's/.*counter packets \([0-9]*\).*/\1/p' | head -1
}

before="$(forward_packets)"
echo "forward counter before=${before}"

sudo nft add table inet aic_probe
sudo nft add chain inet aic_probe forward '{ type filter hook forward priority filter - 10; policy accept; }'
sudo nft add rule inet aic_probe forward counter

docker network create --subnet 10.200.250.0/26 --gateway 10.200.250.1 aicx-probe >/dev/null
docker run --rm --network aicx-probe --cap-drop NET_ADMIN --cap-drop NET_RAW --cap-drop SYS_ADMIN \
  alpine wget -q -T 3 -O /dev/null http://1.1.1.1/ || true

after="$(forward_packets)"
probe="$(sudo nft list chain inet aic_probe forward | sed -n 's/.*counter packets \([0-9]*\).*/\1/p' | head -1)"
echo "forward counter after=${after} probe counter=${probe}"
echo "--- br_netfilter ---"
lsmod | grep br_netfilter || echo "br_netfilter not loaded"
echo "--- probe chain ---"
sudo nft list chain inet aic_probe forward

docker network rm aicx-probe >/dev/null
sudo nft delete table inet aic_probe
echo CLEAN
