#!/bin/bash
# Build release artifacts into dist-out/:
#   lunar-cloud-init-VERSION-x86_64.tar.xz  install tree under lunar-cloud-init-VERSION-x86_64/,
#                                           with the source it was built from in src/
#   lunar-cloud-init-VERSION.tar.gz         source with vendored modules
#   SHA256SUMS
# Needs GNU tar (reproducible archives). Usage: scripts/release.sh 0.1.0
set -euo pipefail

VERSION=${1:?usage: $0 VERSION}
VERSION=${VERSION#v}
TOP=$(cd "$(dirname "$0")/.." && pwd)
OUT=$TOP/dist-out
TAR=$(command -v gtar || command -v tar)
"$TAR" --version | grep -q GNU || { echo "GNU tar required" >&2; exit 1; }
EPOCH=$(git -C "$TOP" log -1 --format=%ct 2>/dev/null || date +%s)
TARFLAGS=(--sort=name --owner=0 --group=0 --numeric-owner --mtime="@$EPOCH" --format=gnu)

rm -rf "$OUT" && mkdir -p "$OUT"
STAGE=$(mktemp -d)
trap 'rm -rf "$STAGE"' EXIT

# source with vendored dependencies, so it builds offline
SRC=$STAGE/lunar-cloud-init-$VERSION
git -C "$TOP" archive --format=tar --prefix="lunar-cloud-init-$VERSION/" HEAD | "$TAR" -C "$STAGE" -xf -
(cd "$SRC" && go mod vendor)
"$TAR" "${TARFLAGS[@]}" -C "$STAGE" -cf - "lunar-cloud-init-$VERSION" | gzip -n -9 >"$OUT/lunar-cloud-init-$VERSION.tar.gz"

# binary tree (one top-level directory, as lunar unpacks into its build dir),
# built from the source above, which it also carries in src/
BIN=lunar-cloud-init-$VERSION-x86_64
TREE=$STAGE/$BIN
mkdir -p "$TREE/usr/bin" "$TREE/usr/share/doc/lunar-cloud-init"
(cd "$SRC" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -mod=vendor -trimpath -buildvcs=false \
	-ldflags "-s -w -X main.version=$VERSION" -o "$TREE/usr/bin/cloud-init" ./cmd/cloud-init)
cp -a "$SRC" "$TREE/src"
cp -a "$SRC/dist/." "$TREE/"
cp "$SRC/docs/supported-keys.md" "$SRC/README.md" "$TREE/usr/share/doc/lunar-cloud-init/"
# the install tree's modes; src/ keeps the ones from git
find "$TREE" -path "$TREE/src" -prune -o -type d -exec chmod 755 {} +
find "$TREE" -path "$TREE/src" -prune -o -type f -exec chmod 644 {} +
chmod 755 "$TREE/usr/bin/cloud-init"
"$TAR" "${TARFLAGS[@]}" -C "$STAGE" -cJf "$OUT/$BIN.tar.xz" "$BIN"

(cd "$OUT" && sha256sum ./*.tar.* | sed 's# \./# #' > SHA256SUMS)
cat "$OUT/SHA256SUMS"
