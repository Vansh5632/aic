#!/usr/bin/env bash
# Print the guest versions recorded in a qualification result.
set -euo pipefail
printf 'kernel=%s\n' "$(uname -r)"
printf 'docker=%s\n' "$(docker info --format '{{.ServerVersion}}')"
printf 'systemd=%s\n' "$(systemd --version | head -1)"
printf 'nft=%s\n' "$(nft --version)"
printf 'iptables=%s\n' "$(iptables --version)"
