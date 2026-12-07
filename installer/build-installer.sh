#!/bin/sh
# Build dist/RiditFlow-Setup.exe (needs NSIS 3: apt-get install nsis).
# Run ../build.sh first so dist/RiditFlow.exe is current.
set -e
cd "$(dirname "$0")"
test -f ../dist/RiditFlow.exe || { echo "dist/RiditFlow.exe missing - run ../build.sh first"; exit 1; }
makensis -V3 -WX RiditFlow.nsi
ls -l ../dist/RiditFlow-Setup.exe
