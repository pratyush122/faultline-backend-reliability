#!/usr/bin/env bash
set -euo pipefail

TAG="${1:-v1.1.0}"
REPO="pratyush122/faultline-backend-reliability"
BASE="https://github.com/${REPO}/releases/download/${TAG}"
DEST="/opt/faultline"
TMPDIR="$(mktemp -d)"
trap 'rm -rf "$TMPDIR"' EXIT

echo "Downloading Faultline ${TAG} (linux/arm64) checksums..."
curl -fsSL "${BASE}/checksums.txt" -o "${TMPDIR}/checksums.txt"

mkdir -p "$DEST" /var/lib/faultline/artifacts
for bin in faultline faultline-api faultline-worker; do
  asset="${bin}-linux-arm64"
  echo "Downloading ${asset}..."
  curl -fsSL "${BASE}/${asset}" -o "${TMPDIR}/${asset}"
  grep "  ${asset}$" "${TMPDIR}/checksums.txt" > "${TMPDIR}/${asset}.sha256"
  (cd "$TMPDIR" && sha256sum -c "${asset}.sha256")
  install -m 0755 "${TMPDIR}/${asset}" "${DEST}/${bin}"
done

echo "Installed ${TAG} binaries to ${DEST}:"
"${DEST}/faultline" version
