#!/usr/bin/env bash
set -euo pipefail

if [ "${1:-}" = "" ]; then
  echo "Usage: $0 <version>" >&2
  exit 1
fi

VERSION="$1"
if [ -z "${GITHUB_REPOSITORY:-}" ]; then
  echo "GITHUB_REPOSITORY must be set to build a GHCR image tag" >&2
  exit 1
fi
# New GHCR packages are PRIVATE by default — see create-docker-manifest.sh
# header for the one-time visibility change needed for anonymous pulls.
IMAGE="ghcr.io/$(echo "$GITHUB_REPOSITORY" | tr '[:upper:]' '[:lower:]')"

# Filter by platform.architecture rather than relying on positional [0]:
# `docker/build-push-action` with default provenance produces an OCI image
# index containing the platform image manifest AND a provenance attestation
# manifest. Selecting by architecture survives any buildx ordering change.
AMD64_DIGEST=$(docker manifest inspect "${IMAGE}:v${VERSION}-ubi9-amd64" | jq -er '.manifests[] | select(.platform.architecture == "amd64") | .digest')
ARM64_DIGEST=$(docker manifest inspect "${IMAGE}:v${VERSION}-ubi9-arm64" | jq -er '.manifests[] | select(.platform.architecture == "arm64") | .digest')

echo "UBI9 AMD64 digest: ${AMD64_DIGEST}"
echo "UBI9 ARM64 digest: ${ARM64_DIGEST}"

docker manifest create \
    "${IMAGE}:v${VERSION}-ubi9" \
    "${IMAGE}@${AMD64_DIGEST}" \
    "${IMAGE}@${ARM64_DIGEST}"

docker manifest push "${IMAGE}:v${VERSION}-ubi9"

if [[ "$VERSION" != *-* ]]; then
    docker manifest create \
        "${IMAGE}:latest-ubi9" \
        "${IMAGE}@${AMD64_DIGEST}" \
        "${IMAGE}@${ARM64_DIGEST}"

    docker manifest push "${IMAGE}:latest-ubi9"
fi
