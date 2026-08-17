#!/usr/bin/env bash
# Build the lan-camera-bridge RPM inside WSL (Ubuntu).
#
# Expects dist/lan-camera-bridge-linux-amd64 to already exist (cross-compiled
# from Windows via `task build:linux`). Produces dist/lan-camera-bridge-1.0.0-1.x86_64.rpm.
set -euo pipefail

cd "$(dirname "$0")"

DIST="../../dist"
BIN="$DIST/lan-camera-bridge-linux-amd64"
if [ ! -f "$BIN" ]; then
    echo "missing $BIN - run: task build:linux" >&2
    exit 1
fi

# rpmbuild tooling on Ubuntu needs the `rpm` package.
if ! command -v rpmbuild >/dev/null 2>&1; then
    echo "installing rpmbuild..." >&2
    sudo apt-get update -qq
    sudo apt-get install -y -qq rpm >/dev/null
fi

TOPDIR="$HOME/rpmbuild"
rm -rf "$TOPDIR"
mkdir -p "$TOPDIR"/{BUILD,RPMS,SOURCES,SPECS,SRPMS}

cp "$BIN" "$TOPDIR/SOURCES/lan-camera-bridge-linux-amd64"
cp lan-camera-bridge.service "$TOPDIR/SOURCES/"
cp ../../LICENSE "$TOPDIR/SOURCES/"
cp lan-camera-bridge.spec "$TOPDIR/SPECS/"

rpmbuild --define "_topdir $TOPDIR" -bb "$TOPDIR/SPECS/lan-camera-bridge.spec"

mkdir -p "$DIST"
cp "$TOPDIR/RPMS/x86_64/lan-camera-bridge"*.rpm "$DIST/"
echo "RPM built:"
ls -lh "$DIST"/lan-camera-bridge*.rpm