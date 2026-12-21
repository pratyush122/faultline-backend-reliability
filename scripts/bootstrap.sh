#!/usr/bin/env bash
set -euo pipefail

echo "Checking Faultline Phase 0 prerequisites..."
go version
git --version

if command -v docker >/dev/null 2>&1; then
  docker --version
else
  echo "WARN: docker not found (required starting in Phase 1/2)."
fi

go run ./cmd/faultline doctor
