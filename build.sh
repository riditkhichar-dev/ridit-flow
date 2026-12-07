#!/bin/sh
# Rebuild RiditFlow.exe from Linux/macOS (needs Go 1.22+; go-winres only if the icon changes).
set -e
cd "$(dirname "$0")"
# Icon/version resources: go install github.com/tc-hib/go-winres@latest && go-winres make --arch amd64
GOOS=windows GOARCH=amd64 go vet ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-H windowsgui -s -w" -o dist/RiditFlow.exe .
ls -lh dist/RiditFlow.exe
# Installer: installer/build-installer.sh (needs makensis)
