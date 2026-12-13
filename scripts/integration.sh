#!/bin/sh
# Integration test against your museum. Run `ente-mcp login` first.
# Prints only counts and image dimensions, never decrypted names.
set -eu
cd "$(dirname "$0")/.."
go build -o out/ente-mcp ./cmd/ente-mcp
ENTE_MCP_BIN="$PWD/out/ente-mcp" go test -tags integration -count=1 -v -run TestIntegration ./cmd/ente-mcp
