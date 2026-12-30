#!/usr/bin/env bash
set -euo pipefail

cd src
export CGO_ENABLED=0
# Check the executable's dependency graph. ./... also selects standalone client packages.
go build -tags=noclient -o "${RUNNER_TEMP}/wsfs-noclient$(go env GOEXE)" .
deps=$(go list -deps -tags=noclient .)
if grep -E '^(wsfs-core/internal/(cmd/mount|client)|github\.com/(hanwen/go-fuse|winfsp/cgofuse))(/|$)' <<< "$deps"; then
    echo "Unexpected client or FUSE dependencies in noclient build" >&2
    exit 1
fi
