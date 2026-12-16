#!/usr/bin/env bash
# Runs the Go toolchain in a container, so the host doesn't need Go installed.
# Usage: ./dev.sh go test ./...
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"
mkdir -p .cache
exec docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/src" -w /src \
  -e HOME=/src/.cache -e GOCACHE=/src/.cache/build -e GOMODCACHE=/src/.cache/mod \
  -e CGO_ENABLED=0 golang:1.27-alpine "$@"
