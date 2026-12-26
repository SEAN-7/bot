#!/bin/sh
# Run the privilege tests as root where they cannot touch the real machine:
# called by test.sh in new mount and process namespaces, with the directory
# that holds daemon.test and replay, and the source.
set -eu
[ "$$" = 1 ] || { echo "run test.sh instead" >&2; exit 1; }
mount --make-rprivate /
mount -t tmpfs -o mode=755 tmpfs /mnt
mkdir /mnt/src /mnt/tests
cp "$1/daemon.test" "$1/replay" /mnt/tests/
mount --bind "$2" /mnt/src
for d in etc var; do
	mkdir "/mnt/$d" "/mnt/$d.work"
	mount -t overlay overlay -o "lowerdir=/$d,upperdir=/mnt/$d,workdir=/mnt/$d.work" "/$d"
done
for d in home run; do mount -t tmpfs -o mode=755 tmpfs "/$d"; done
mount -t tmpfs -o mode=1777 tmpfs /tmp
for tool in pkill pgrep crontab gpasswd loginctl systemctl getent setsid useradd userdel setfacl; do
	command -v "$tool" >/dev/null || { echo "missing $tool" >&2; exit 1; }
done
useradd --system --no-create-home --user-group agent-test
useradd --system --no-create-home agent-test-provider
# The daemon under test makes cgroups below its own, as in its service. The
# limits keep a runaway command from the machine.
group="/sys/fs/cgroup/agent-test-$(basename "$1")"
trap 'echo 1 >"$group/cgroup.kill"; sleep 0.2; find "$group" -depth -type d -exec rmdir {} +' EXIT
mkdir "$group"
echo 500 >"$group/pids.max"
echo 500M >"$group/memory.max"
echo "50000 100000" >"$group/cpu.max"
cd /mnt/src/internal/daemon
(
	echo 0 >"$group/cgroup.procs"
	AGENT_ROOT_TESTS=1 REPLAY_BIN=/mnt/tests/replay TMPDIR=/mnt/tests exec /mnt/tests/daemon.test -test.run "${3:-Privilege}" -test.v
)
