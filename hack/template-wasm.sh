#!/bin/sh
set -eu

# template-wasm.sh: build the sandbox program of the wasm template renderer.
#
# The program is the template engine compiled to WebAssembly. The renderer embeds
# it, so every build of the controller needs it, and git does not hold it. The
# `generate` Makefile target, Dockerfile.standalone and the Tiltfile all call this
# script, so that they build the same file.
#
# Usage:
#   hack/template-wasm.sh [<build tags> <output file name>]
#
# With no argument it builds engine.wasm, the program that the controller embeds.

cd "$(dirname "$0")/../runtime"
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags='-s -w' \
    -tags "${1:-}" -o "template/v2/wasm/${2:-engine.wasm}" ./template/v2/wasm/guest
