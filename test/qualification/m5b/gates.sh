#!/usr/bin/env bash
# FR-52 image compatibility. This gate requires a daemon with userns-remap already enabled.
# It does not enable remap and it does not record itself as a pass when the images were not started.
set -u

if ! docker info >/dev/null 2>&1; then
  echo "FAIL docker is not available"
  echo "note: FR-52 was not run"
  exit 1
fi
remap="$(docker info --format '{{json .SecurityOptions}}' 2>/dev/null || true)"
if [[ "$remap" != *userns* ]]; then
  echo "FAIL docker userns-remap is not enabled"
  echo "note: FR-52 was not run"
  exit 1
fi
fails=0
for image in alpine:latest debian:bookworm-slim; do
  if docker run --rm "$image" true >/dev/null 2>&1; then
    echo "PASS $image started under userns-remap"
  else
    echo "FAIL $image did not start under userns-remap"
    fails=$((fails + 1))
  fi
done
distroless="${M5B_DISTROLESS:-gcr.io/distroless/static-debian12}"
err="$(docker run --rm "$distroless" true 2>&1 || true)"
if [[ "$err" == *"executable file not found"* ]]; then
  echo "PASS $distroless reached process start under userns-remap"
else
  echo "FAIL $distroless: $err"
  fails=$((fails + 1))
fi
echo "failures=$fails"
[[ "$fails" == 0 ]]
