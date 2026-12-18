#!/usr/bin/env bash
# Build the lightweight CubeSandbox bridge image (distroless, no substrate tools).
#
# Cross-compiles the bridge binary on the host with Go's native cross-compiler
# (building inside Docker under QEMU on arm64 Macs segfaults in the asm step),
# then packs it into a distroless image. Build context is the repo root.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../.." && pwd)"
BIN_DIR="$SCRIPT_DIR/bin"
IMAGE="${IMAGE:-cloudtty-bridge:cubesandbox}"
PLATFORM="${PLATFORM:-linux/amd64}"
GOARCH="${GOARCH:-amd64}"

mkdir -p "$BIN_DIR"
BIN="$BIN_DIR/bridge-linux-${GOARCH}"

echo "[1/2] cross-compile bridge -> ${BIN} (GOOS=linux GOARCH=${GOARCH})"
cd "$REPO_ROOT"
CGO_ENABLED=0 GOOS=linux GOARCH="${GOARCH}" \
    go build -mod=vendor -ldflags="-s -w" -o "$BIN" ./cmd/bridge

echo "[2/2] docker build --platform ${PLATFORM} -t ${IMAGE}"
docker build --platform "$PLATFORM" \
    -f "$SCRIPT_DIR/Dockerfile.cubesandbox" -t "$IMAGE" "$REPO_ROOT"

echo "Done. Image ${IMAGE}:"
docker images "$IMAGE" --format '{{.Repository}}:{{.Tag}} {{.Size}}'
