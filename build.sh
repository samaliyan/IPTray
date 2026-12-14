#!/bin/sh
# Cross-build from Linux/macOS
set -e
cd "$(dirname "$0")"
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o IPTray.exe .
cp IPTray.exe setup/IPTray.exe
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o IPTray-Setup.exe ./setup
