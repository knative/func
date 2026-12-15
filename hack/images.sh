#!/usr/bin/env bash

set -o errexit
set -o nounset
set -o pipefail

# Push the locally built func-util image under the reference the func binary
# embeds (see docs/func-utils-image.md), with the local registry in place of
# the registry host. The kind cluster mirrors ghcr.io and quay.io to the local
# registry (hack/cluster.sh), so in-cluster pulls of that reference find it.
EMBEDDED_IMG="$(make -C "$(dirname "$0")/.." -s --no-print-directory func-utils-image)"
FUNC_UTILS_IMG="registry.localtest.me/${EMBEDDED_IMG#*/}"

CGO_ENABLED=0 go build -o "func-util" -trimpath -ldflags '-w -s' ./cmd/func-util

docker build . -f Dockerfile.utils -t "${FUNC_UTILS_IMG}" --build-arg FUNC_UTIL_BINARY=func-util
docker push "${FUNC_UTILS_IMG}"

# Build custom buildah image for tests, under the reference the s2i task of
# the func binary embeds (BUILDAH_IMG overrides it, as in the Makefile). That
# reference must be a tag: the added layer changes the digest.
# This image will accept registries ending with .cluster.local as insecure (non-TLS).
BUILDAH_IMG="$(make -C "$(dirname "$0")/.." -s --no-print-directory buildah-image)"
go install github.com/google/go-containerregistry/cmd/crane@v0.21.5
# crane downloads the base image, and a download can break partway. It
# writes to a file, not to a pipe into ctr, so a failed try can be run
# again: a retry cannot take back what crane already wrote to a pipe.
image_tar="$(mktemp)"
trap 'rm -f "${image_tar}"' EXIT
attempt=1
until crane append --base="${BUILDAH_IMG}" \
                   --new_layer="$(dirname "$0")/allow-insecure.tar" \
                   --new_tag="${BUILDAH_IMG}" \
                   --output="${image_tar}"; do
  if [ "${attempt}" -ge 3 ]; then
    echo "crane append failed ${attempt} times" >&2
    exit 1
  fi
  attempt=$((attempt + 1))
  echo "crane append failed, trying again in 10 seconds (try ${attempt} of 3)" >&2
  sleep 10
done
docker exec -i func-control-plane ctr -n=k8s.io images import - < "${image_tar}"
