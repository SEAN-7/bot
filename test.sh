#!/bin/sh
# Run every test. With a commit, run only what the changes since it can affect.
# .githooks/pre-push does that for each push to main.
set -eu
cd "$(dirname "$0")"
unset $(git rev-parse --local-env-vars) # set in a hook, and would mislead tests that use git
PATH=$PATH:/usr/local/go/bin
top=$PWD
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

changed=all
if [ $# -gt 0 ]; then changed=$(git diff --name-only --no-renames "$1" HEAD); fi
touches() { [ "$changed" = all ] || echo "$changed" | grep -Eq "$1"; }

for f in .githooks/pre-push bot/scripts/*.sh; do sh -n "$f"; done
if git grep -nE '^(<<<<<<<|>>>>>>>) '; then
	echo 'unresolved merge conflict' >&2
	exit 1
fi

# Run a check in the background, keeping its output for a failure.
jobs=
check() { # name command...
	name=$1
	shift
	jobs="$jobs $name"
	(
		start=$(date +%s)
		"$@" >"$tmp/$name.log" 2>&1 && echo ok >"$tmp/$name.ok"
		echo "$name: $(cat "$tmp/$name.ok" 2>/dev/null || echo FAILED) in $(($(date +%s) - start))s"
	) &
	[ -z "${HEAVY:-}" ] || wait # a shared machine has no time for two at once
}

harness() { cd bot && go vet ./... && go test ./...; }
release() { # it writes to its tree, so give it a clean copy
	git clone -q --shared . "$tmp/release" && sh "$tmp/release/bot/scripts/release_test.sh"
}
# Privilege tests make users, so they run as root in a private copy of the
# machine's directories. Without systemd there they skip only login lingering.
privilege() {
	cd bot
	go test -c -o "$tmp/daemon.test" ./internal/daemon
	go build -o "$tmp/replay" ./plugins/replay
	sudo -n env PATH=/usr/sbin:/usr/bin:/sbin:/bin unshare --mount --pid --fork --mount-proc --kill-child \
		sh "$top/bot/scripts/root_test.sh" "$tmp" "$top/bot"
}

if touches '^bot/' && { [ "$changed" = all ] || echo "$changed" | grep '^bot/' | grep -qv '^bot/docs/'; }; then
	# A machine that others share can have a "heavy", which runs one job at a time.
	if [ -z "${HEAVY:-}" ] && command -v heavy >/dev/null; then
		rm -rf "$tmp"
		exec heavy sh test.sh "$@"
	fi
	check harness harness
	check privilege privilege
	check release release
fi
wait
for j in $jobs; do
	[ -f "$tmp/$j.ok" ] || { cat "$tmp/$j.log" >&2; failed=1; }
done
[ -z "${failed:-}" ] || exit 1
echo "passed:${jobs:- nothing to test}"
