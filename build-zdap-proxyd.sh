#!/bin/sh

VERSION=$(date +%Y-%m-%dT%H.%M.%S)-$(git log -1 --pretty=format:"%h")
REVISION=$(git rev-parse HEAD)$(git diff --quiet HEAD || echo -dirty)
IMAGE_NAME=modfin/zdap-proxy

BUILDER=$(docker buildx create) || exit 1

docker buildx build --builder=${BUILDER} -f Dockerfile.zdap-proxy \
    --label "org.opencontainers.image.revision=${REVISION}" \
    --label "org.opencontainers.image.source=https://github.com/modfin/zdap" \
    --label "se.modularfinance.image.path=." \
    --push \
    --platform=linux/amd64,linux/arm64 \
    -t ${IMAGE_NAME}:latest \
    -t ${IMAGE_NAME}:${VERSION} \
    . || exit 1

docker buildx rm "${BUILDER}"