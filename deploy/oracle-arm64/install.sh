#!/usr/bin/env bash
set -euo pipefail

TAG="${1:-v1.1.0}"
if [[ ! "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+([-.][A-Za-z0-9.]+)?$ ]]; then
  echo "Invalid release tag format: ${TAG} (expected vX.Y.Z)" >&2
  exit 2
fi

REPO="pratyush122/faultline-backend-reliability"
BASE="https://github.com/${REPO}/releases/download/${TAG}"
DEST="/opt/faultline"
TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

echo "Downloading Faultline ${TAG} (linux/arm64) checksums..."
curl -fsSL "${BASE}/checksums.txt" -o "${TMPDIR}/checksums.txt"

mkdir -p "$DEST" /var/lib/faultline/artifacts
for bin in faultline api worker httpproxy pgproxy; do
  asset="${bin}_linux_arm64"
  if [ "$bin" = "faultline" ]; then
    target="faultline"
  else
    target="faultline-${bin}"
  fi
  echo "Downloading ${asset}..."
  curl -fsSL "${BASE}/${asset}" -o "${TMPDIR}/${asset}"
  grep -E "^[0-9a-f]{64}  ${asset}\$" "${TMPDIR}/checksums.txt" > "${TMPDIR}/${asset}.sha256"
  if [ "$(wc -l < "${TMPDIR}/${asset}.sha256")" -ne 1 ]; then
    echo "Expected exactly one checksum entry for ${asset}" >&2
    exit 1
  fi
  (cd "$TMPDIR" && sha256sum -c "${asset}.sha256")
  install -m 0755 "${TMPDIR}/${asset}" "${DEST}/${target}"
done

echo "Installed ${TAG} binaries to ${DEST}:"
"${DEST}/faultline" version
