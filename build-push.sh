#!/usr/bin/env bash
# Build and push a multi-arch NeoCDN image with Docker Buildx.
# Usage: ./build-push.sh
# Override: REGISTRY=ghcr.io IMAGE=pcmehrdad/neo-cdn TAG=v1.0.0 PLATFORMS=linux/amd64 ./build-push.sh
# Requires: docker login "$REGISTRY"
set -euo pipefail
cd "$(dirname "$0")"

REGISTRY="${REGISTRY:-ghcr.io}"
IMAGE="${IMAGE:-pcmehrdad/neo-cdn}"
TAG="${TAG:-latest}"
PLATFORMS="${PLATFORMS:-linux/amd64,linux/arm64}"
BUILDER="${BUILDER:-neo-cdn-builder}"
REF="${REGISTRY}/${IMAGE}:${TAG}"

if ! docker buildx inspect "$BUILDER" >/dev/null 2>&1; then
	docker buildx create --name "$BUILDER" --driver docker-container --use
else
	docker buildx use "$BUILDER"
fi

echo "Building & pushing ${REF} (${PLATFORMS})"
docker buildx build \
	--platform "$PLATFORMS" \
	-t "$REF" \
	--push \
	.

echo "Done: ${REF}"
