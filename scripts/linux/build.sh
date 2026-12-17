#!/usr/bin/env bash
# build.sh - build reverse-offline for Linux and Windows (needs Go 1.23+). Usage: ./build.sh
set -e
cd "$(dirname "$0")/../.."
go vet ./...
go build -trimpath -ldflags "-s -w" -o reverse-offline ./cmd/reverse-offline
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o reverse-offline.exe ./cmd/reverse-offline
ls -la reverse-offline reverse-offline.exe
