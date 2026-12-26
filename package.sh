#!/bin/bash
# Builds the downloads into dist/.
set -euo pipefail
cd "$(dirname "$0")"
rm -rf dist && mkdir -p dist/deskline-server
export CGO_ENABLED=0
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H windowsgui -s -w" -o dist/DeskLine.exe .
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-H windowsgui -s -w" -o dist/DeskLine-Companion.exe ./companion
cp dist/DeskLine-Companion.exe dist/deskline-server/
GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o dist/deskline-server/deskline .
cp packaging/* LICENSE THIRD_PARTY_NOTICES.md DISCLAIMER.md PRIVACY.md dist/deskline-server/
tar -C dist --owner=0 --group=0 -czf dist/deskline-server.tar.gz deskline-server
