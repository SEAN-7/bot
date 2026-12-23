#!/bin/sh
# Checks install.sh syntax and that release builds are reproducible and verifiable.
set -eu
cd "$(dirname "$0")/.."
backup=$(mktemp -d)
cp install.sh "$backup/"
restore() { cp "$backup/install.sh" install.sh; rm -rf "$backup"; }
trap restore EXIT

sh -n install.sh
grep -q '^# BEGIN CHECKSUMS$' install.sh
# A truncated download must not run a partial script: everything is in main.
tail -n 1 install.sh | grep -q '^main "\$@"$' || { echo "install.sh must end by calling main" >&2; exit 1; }

sh scripts/release.sh 0.0.0-test >/dev/null
cp dist/SHA256SUMS "$backup/first"
grep -q '^VERSION=0.0.0-test$' install.sh
grep -q '^SHA_plugin_openai_compatible_linux_arm64=' install.sh
grep -q '^SHA_plugin_openai_linux_arm64=' install.sh
sh scripts/release.sh 0.0.0-test >/dev/null
cmp "$backup/first" dist/SHA256SUMS || { echo "builds are not reproducible" >&2; exit 1; }

sh scripts/release.sh 0.0.0-test --verify >/dev/null

# Exercise the installer against a local release without touching the service.
sed '/^main "\$@"$/d' install.sh >"$backup/functions"
. "$backup/functions"
for version in "" 0.4.1 0.8.9 0.9 corrupt; do
	if supported_upgrade "$version"; then echo "accepted unsupported version $version" >&2; exit 1; fi
done
for version in 0.9.0 0.10.0 1.0.0; do supported_upgrade "$version"; done
tmp=$backup
git clone -q --no-hardlinks .. "$tmp/repo"
cp install.sh "$tmp/repo/bot/"
git -C "$tmp/repo" -c user.name=test -c user.email=test@example.org commit -qm release --allow-empty -a
git -C "$tmp/repo" tag "v$VERSION"
checkout_source "file://$tmp/repo" "$tmp/source"
test "$(git -C "$tmp/source" rev-parse HEAD)" = "$(git -C "$tmp/repo" rev-parse HEAD)"
test -z "$(git -C "$tmp/source" remote)"
if SHA_source=wrong checkout_source "file://$tmp/repo" "$tmp/bad" 2>/dev/null; then
 echo "installer accepted a different source tree" >&2
 exit 1
fi

# Exercise the published offline archive without allowing network transports.
cp -r dist "$tmp/repo/bot/"
cp scripts/bundle.sh "$tmp/repo/bot/scripts/"
sh "$tmp/repo/bot/scripts/bundle.sh" "$VERSION"
(cd "$tmp/repo/bot/dist" && sha256sum -c SHA256SUMS >/dev/null)
offline=$tmp/offline
mkdir "$offline"
tar -xzf "$tmp/repo/bot/dist/agent-offline-linux-amd64.tar.gz" -C "$offline"
GIT_ALLOW_PROTOCOL=file checkout_source "$offline/source.bundle" "$tmp/offline-source"
download agent-linux-amd64 "$tmp/binary"
cmp "$tmp/binary" dist/agent-linux-amd64
test -f "$offline/plugin-openai-linux-amd64"
test -s "$offline/LICENSE"
test -s "$offline/NOTICE"
if download missing "$tmp/missing" 2>/dev/null; then exit 1; fi

sed 's/^\(SHA_agent_linux_amd64=\).*/\10000/' install.sh >"$backup/corrupt" && cp "$backup/corrupt" install.sh
if sh scripts/release.sh 0.0.0-test --verify >/dev/null 2>&1; then
	echo "verify accepted a corrupted checksum" >&2
	exit 1
fi
echo "release_test: ok"
