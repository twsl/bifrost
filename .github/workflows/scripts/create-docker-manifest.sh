#!/usr/bin/env bash
set -euo pipefail

# Validate input argument
if [ "${1:-}" = "" ]; then
  echo "Usage: $0 <version>" >&2
  exit 1
fi

VERSION="$1"
if [ -z "${GITHUB_REPOSITORY:-}" ]; then
  echo "GITHUB_REPOSITORY must be set to build a GHCR image tag" >&2
  exit 1
fi
# GHCR creates new container packages as PRIVATE by default. Until a maintainer
# flips visibility for the package, anonymous pulls return 403/404 even after a
# successful push here.
IMAGE="ghcr.io/$(echo "$GITHUB_REPOSITORY" | tr '[:upper:]' '[:lower:]')"

# Get the actual image digests from the platform-specific builds.
# Filter by platform.architecture rather than relying on positional [0]:
# `docker/build-push-action` with default provenance creates an OCI image
# index containing the platform image manifest AND a provenance attestation
# manifest, and the ordering is not guaranteed. Selecting by architecture
# is robust to buildx changing the layout.
AMD64_DIGEST=$(docker manifest inspect "${IMAGE}:v${VERSION}-amd64" | jq -er '.manifests[] | select(.platform.architecture == "amd64") | .digest')
ARM64_DIGEST=$(docker manifest inspect "${IMAGE}:v${VERSION}-arm64" | jq -er '.manifests[] | select(.platform.architecture == "arm64") | .digest')

echo "AMD64 digest: ${AMD64_DIGEST}"
echo "ARM64 digest: ${ARM64_DIGEST}"

# Create manifest for versioned tag using digests
docker manifest create \
    "${IMAGE}:v${VERSION}" \
    "${IMAGE}@${AMD64_DIGEST}" \
    "${IMAGE}@${ARM64_DIGEST}"

docker manifest push "${IMAGE}:v${VERSION}"

# Create latest manifest only for stable versions
if [[ "$VERSION" != *-* ]]; then
    docker manifest create \
        "${IMAGE}:latest" \
        "${IMAGE}@${AMD64_DIGEST}" \
        "${IMAGE}@${ARM64_DIGEST}"

    docker manifest push "${IMAGE}:latest"
fi
