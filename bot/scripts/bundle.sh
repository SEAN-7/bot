#!/bin/sh
# Run after scripts/release.sh --verify in a full checkout of the release tag.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
test "$(git rev-parse "v$1^{commit}")" = "$(git rev-parse HEAD)"
test "$(git rev-parse --is-shallow-repository)" = false
git bundle create "$tmp/source.bundle" "refs/tags/v$1"
cd dist
for arch in amd64 arm64; do
	file="agent-offline-linux-$arch.tar.gz"
	tar -czf "$file" LICENSE NOTICE install.sh "agent-linux-$arch" plugin-*-linux-"$arch" -C "$tmp" source.bundle
	sha256sum "$file" >>SHA256SUMS
done
