#!/bin/sh
# Install or upgrade the agent harness on a Linux VM.
#
#   sh install.sh --offline DIR [--stage]
#   curl -fsSL https://raw.githubusercontent.com/SEAN-7/bot/vX.Y.Z/bot/install.sh | sudo sh
set -eu

REPO=SEAN-7/bot
# BEGIN CHECKSUMS
VERSION=0.10.0
SHA_source=e54d17bdd50c810ddd385b8d6aaee2c8114dd1c597b11452e508326ab982be6a
SHA_agent_linux_amd64=fb4e8acf355f63d13f6eb4d1ba12c1660f4590d7cfba86d7b51c1752a52039ee
SHA_agent_linux_arm64=e5956008c9b2c3598e994e4896232d965377d4d6fbf05cc6a46d456f6d9dd20f
SHA_plugin_anthropic_linux_amd64=367f5ef85c293be1591e1c3a1bd0704b480f69ccb73fd35dd8e2681af15ee1e6
SHA_plugin_anthropic_linux_arm64=a47acbe52098c4b34d7a3fd4eb906bd26e84e8e4a0c3e997edd0ebf362a69892
SHA_plugin_openai_compatible_linux_amd64=56ee7d762e65548bd9e248d630e269e49cfbcf4cfd472602b91dc0951035dc72
SHA_plugin_openai_compatible_linux_arm64=1f69cab231b6d392648e8694c3b43320551620d29b1d967a0f60f6072e9134eb
SHA_plugin_openai_linux_amd64=d01ccae2858ed871a2cde0afefa478c48b0a525c81b0a3c84670ab98c7401685
SHA_plugin_openai_linux_arm64=1c45e066f80df0121e93907e4dec8b6d2874ede6943ab82ced28e207b2c50292
SHA_plugin_replay_linux_amd64=0bbf536038287109bbd670ef9147d0f4863fd6f68f2b4a5dad32d9adecd3b845
SHA_plugin_replay_linux_arm64=63a597232327f95fdf848678dd2b9bcdaabc48e45e9b4f548b21ffd0e79d5aaf
SHA_cloud_linux_amd64=d2f709119a32d096a8d098869608d9bdb9c435d89bff084cd1b3001e483f4d9f
# END CHECKSUMS

ROLLBACK=no
source_dir=/var/lib/agent/source
stage=

# Clone just the release's history, with no installer credentials or local
# objects. The release script pins the tree apart from its own checksum block.
checkout_source() (
	umask 022
	git clone -q --single-branch --branch "v$VERSION" --no-checkout "$1" "$2"
	cd "$2"
	git ls-tree -r HEAD | sed '/	bot\/install\.sh$/d' >"$tmp/tree"
	git show HEAD:bot/install.sh >"$tmp/installer"
	sed '/^# BEGIN CHECKSUMS$/,/^# END CHECKSUMS$/d' "$tmp/installer" >>"$tmp/tree"
	[ "$(sha256sum "$tmp/tree" | cut -d' ' -f1)" = "$SHA_source" ] || { echo "source checksum mismatch" >&2; exit 1; }
	git checkout -q --detach HEAD
	git remote remove origin
)

# finish cleans up, and restores the previous binary and service if an
# upgrade failed after it was stopped.
finish() {
	status=$?
	if [ "$status" != 0 ] && [ "$ROLLBACK" = yes ] && [ -n "$stage" ] && [ -d "$stage/previous" ]; then
		if [ -d "$source_dir" ]; then mv "$source_dir" "$stage/failed"; fi
		mv "$stage/previous" "$source_dir"
	fi
	if [ -n "$stage" ]; then rm -rf "$stage"; fi
	if [ "$status" != 0 ] && [ "$ROLLBACK" = yes ] && [ -x /usr/local/bin/agent.prev ]; then
		mv /usr/local/bin/agent.prev /usr/local/bin/agent
		systemctl start agent 2>/dev/null || true
		printf 'install: failed; restored the previous version\n' >&2
	fi
	rm -rf "${tmp:-}"
	exit "$status"
}

# Release assets always come from a single source. No online fallback.
download() {
	if [ -n "$offline" ]; then
		cp "$offline/$1" "$2"
	else
		curl -fsSL -o "$2" "https://github.com/$REPO/releases/download/v$VERSION/$1"
	fi
}

# v0.9.0 converts the old user pool and inboxes.
supported_upgrade() {
	printf '%s\n' "$1" | awk -F. '/^[0-9]+\.[0-9]+\.[0-9]+$/ && ($1 > 0 || $2 >= 9) { ok = 1 } END { exit !ok }'
}

main() {
	offline=
	staging=no
	repo="https://github.com/$REPO.git"
	if [ "${1:-}" = --offline ] && [ "$#" -ge 2 ]; then
		offline=$(CDPATH= cd "$2" && pwd -P)
		repo="$offline/source.bundle"
		export GIT_ALLOW_PROTOCOL=file
		shift 2
		if [ "${1:-}" = --stage ]; then staging=yes; shift; fi
	fi
	if [ "$#" != 0 ]; then
		echo "unknown option: $1" >&2
		exit 2
	fi

	say() { printf '%s\n' "$*"; }
	die() { printf 'install: %s\n' "$*" >&2; exit 1; }
	ask() { # prompt; reads from the terminal even when this script is piped to sh
		printf '%s' "$1" >/dev/tty
		read -r answer </dev/tty
		printf '%s' "$answer"
	}

	[ "$(id -u)" = 0 ] || die "run as root (sudo)"
	[ "$VERSION" != dev ] || die "this install.sh is not from a release; use the one at a release tag"
	[ -n "${SHA_source:-}" ] || die "use install.sh at a release tag"
	if [ -n "$offline" ]; then
		for tool in git setfacl; do command -v "$tool" >/dev/null || die "preinstall $tool on the image"; done
		[ -f "$repo" ] || die "missing $repo"
	else
		command -v curl >/dev/null || die "missing curl"
	fi
	for tool in sha256sum groupadd useradd gpasswd pkill pgrep systemctl loginctl crontab; do
		command -v "$tool" >/dev/null 2>&1 || die "missing required tool: $tool"
	done

	# An upgrade keeps the configuration and creates no main agent. Every
	# completed install records its version (the human may have removed
	# main since); settings.json alone may be a fresh install that failed
	# before choosing a provider, which a rerun finishes as one.
	upgrade=no
	if [ -e /var/lib/agent/version ] || [ -e /etc/agent/agents/main ]; then upgrade=yes; fi

	if [ "$upgrade" = no ]; then
		for path in /home/agent-[0-9]* /home/.inbox/agent-[0-9]*; do
			[ ! -d "$path" ] || die "existing agent state at $path; stage a clean image before restoring"
		done
	fi
	if [ "$staging" = yes ]; then
		[ "$upgrade" = no ] && [ ! -e /etc/systemd/system/agent.service ] || die "--stage needs a clean image"
	elif [ -f /var/lib/agent/restore ] && [ "$(cat /var/lib/agent/restore)" = pending ]; then
		die "restore the staged image first"
	fi

	if [ "$upgrade" = yes ]; then
		installed=$(head -n 1 /var/lib/agent/version 2>/dev/null || true)
		supported_upgrade "$installed" || die "upgrade through v0.9.0 first. For unversioned or pre-0.4.1 installs, start with v0.4.1"
	fi
	[ ! -e /var/lib/agent/pool.json ] || die "complete the v0.9.0 user migration before upgrading"

	# A subagent reaches its owner's inbox through an ACL: the daemon runs
	# setfacl, from the acl package, at every admission.
	if ! command -v setfacl >/dev/null 2>&1; then
		if command -v apt-get >/dev/null 2>&1; then
			DEBIAN_FRONTEND=noninteractive apt-get install -y acl >/dev/null || true
		fi
		command -v setfacl >/dev/null 2>&1 || die "setfacl is missing and could not be installed; install the acl package, without which no subagent can be admitted"
	fi

	if ! command -v git >/dev/null 2>&1; then
		DEBIAN_FRONTEND=noninteractive apt-get install -y git || die "install Git first"
	fi

	case $(uname -m) in
	x86_64) ARCH=amd64 ;;
	aarch64 | arm64) ARCH=arm64 ;;
	*) die "unsupported architecture $(uname -m)" ;;
	esac

	# plugin NAME: download provider plugin NAME from this release, check it
	# against the checksum pinned above and install it. A plugin from
	# elsewhere installs with agent provider install alone.
	plugin() {
		download "plugin-$1-linux-$ARCH" "$tmp/plugin-$1" || return 1
		eval "want=\$SHA_plugin_$(printf %s "$1" | tr - _)_linux_$ARCH"
		got=$(sha256sum "$tmp/plugin-$1" | cut -d' ' -f1)
		[ "$got" = "$want" ] || die "checksum mismatch for plugin-$1-linux-$ARCH: got $got, want $want"
		/usr/local/bin/agent provider install "$1" "$tmp/plugin-$1"
	}

	shipped() { eval "[ -n \"\${SHA_plugin_$(printf %s "$1" | tr - _)_linux_$ARCH:-}\" ]"; }

	say "Installing agent harness v$VERSION ($ARCH)"
	# Downloads go to a directory only root can read (mktemp -d makes it
	# 0700), removed on exit.
	tmp=$(mktemp -d)
	trap finish EXIT
	download "agent-linux-$ARCH" "$tmp/agent" || die "could not download agent-linux-$ARCH"
	eval "want=\$SHA_agent_linux_$ARCH"
	got=$(sha256sum "$tmp/agent" | cut -d' ' -f1)
	[ "$got" = "$want" ] || die "checksum mismatch for agent-linux-$ARCH: got $got, want $want"

	install -d -m 755 -o root -g root /var/lib/agent
	stage=$(mktemp -d /var/lib/agent/.source.XXXXXX)
	checkout_source "$repo" "$stage/new"
	# Git otherwise refuses to inspect a repository owned by another user.
	git config --system --get-all safe.directory | grep -Fxq "$source_dir" ||
		git config --system --add safe.directory "$source_dir"

	# The release installed now is the one to restore if this run fails.
	if [ -x /usr/local/bin/agent ]; then
		cp -p /usr/local/bin/agent /usr/local/bin/agent.prev
		ROLLBACK=yes
	fi
	active=no
	if systemctl is-active --quiet agent 2>/dev/null; then
		active=yes
		say "Stopping the agent; active runs finish first (up to 15 minutes)..."
	fi
	# Whenever the unit exists, even inactive or between restarts, so it
	# does not restart on the new binary before the install is complete.
	if [ "$active" = yes ] || [ -f /etc/systemd/system/agent.service ]; then
		systemctl stop agent
	fi

	install -m 755 -o root -g root "$tmp/agent" /usr/local/bin/agent

	id agent-provider >/dev/null 2>&1 || useradd --system --no-create-home --home-dir / --shell /usr/sbin/nologin agent-provider

	# /etc/agent is traversable (not listable) so agent-provider can reach plugins/;
	# credentials/, agents/ and settings.json stay root-only.
	install -d -m 711 -o root -g root /etc/agent
	install -d -m 700 -o root -g root /etc/agent/credentials /etc/agent/agents
	install -d -m 750 -o root -g agent-provider /etc/agent/plugins
	install -d -m 755 -o root -g root /var/lib/agent /var/log/agent
	[ -f /etc/agent/settings.json ] || printf '{"max_agents": 16}\n' >/etc/agent/settings.json
	chmod 600 /etc/agent/settings.json

	if [ "$staging" = yes ]; then
		printf pending >/var/lib/agent/restore
		install -d -m 755 /etc/systemd/system/agent.service.d
		printf '%s\n' '[Unit]' 'AssertPathExists=/var/lib/agent/restore' >/etc/systemd/system/agent.service.d/restore.conf
	elif [ "$upgrade" = yes ]; then
		# Upgrade: keep the configuration and refresh installed plugins.
		for path in /etc/agent/plugins/*; do
			[ -f "$path" ] || continue
			name=$(basename "$path")
			# A plugin from elsewhere is not this release's to update.
			if ! shipped "$name"; then
				say "keeping plugin $name, which is not part of this release"
				continue
			fi
			if ! plugin "$name" >/dev/null; then
				[ -z "$offline" ] || die "offline plugin update failed: $name"
				say "warning: could not update plugin $name; keeping the installed version"
			fi
		done
	else
		say "Which provider plugin?"
		say "  1) anthropic"
		say "  2) openai-compatible"
		say "  3) openai (Responses API)"
		case $(ask "Choice [1]: ") in
		2) provider=openai-compatible ;;
		3) provider=openai ;;
		*) provider=anthropic ;;
		esac
		plugin "$provider" || die "could not install plugin $provider"
		while :; do
			model=$(ask "Model ID (from the list above): ")
			grep -qF "\"id\": \"$model\"" /var/lib/agent/providers.json && break
			say "Unknown model: $model"
		done
	fi

	cat >/etc/systemd/system/agent.service <<'UNIT'
[Unit]
Description=Agent harness
After=network-online.target
Wants=network-online.target
RequiresMountsFor=/home /etc/agent/agents /var/log/agent /var/lib/agent

[Service]
ExecStart=/usr/local/bin/agent daemon
Restart=always
RestartSec=2
# A stop asks only the daemon to finish: active runs complete (up to 15
# minutes) before it exits, so upgrades and restarts lose no context.
KillMode=mixed
TimeoutStopSec=17min
# A command that runs the machine out of memory is killed by the kernel and
# its agent sees the failure; the rest of the service keeps running.
OOMPolicy=continue

[Install]
WantedBy=multi-user.target
UNIT

	systemctl daemon-reload
	# A daemon that failed to start before this run may have hit systemd's
	# start limit.
	systemctl reset-failed agent 2>/dev/null || true
	if [ -d "$source_dir" ]; then mv "$source_dir" "$stage/previous"; fi
	mv "$stage/new" "$source_dir"
	# The human's chat command is the same binary by another name.
	if [ ! -e /usr/local/bin/bot ] && [ ! -L /usr/local/bin/bot ]; then
		ln -s agent /usr/local/bin/bot
	elif [ "$(readlink /usr/local/bin/bot)" != agent ]; then
		say "warning: /usr/local/bin/bot is something else, so the bot command was not installed"
	fi
	if [ "$staging" = yes ]; then
		printf '%s\n' "$VERSION" >/var/lib/agent/version
		say "Image staged. Restore state and identities before enabling agent."
		return
	fi
	systemctl enable --now agent
	ROLLBACK=no
	rm -f /var/lib/agent/manual/manual.md /var/lib/agent/manual/notes.md /var/lib/agent/manual/version || true
	# The installed version, for the next upgrade. The agent is running by
	# now, so a failure here only warns.
	printf '%s\n' "$VERSION" >/var/lib/agent/version ||
		say "warning: could not record v$VERSION in /var/lib/agent/version; the agent is running v$VERSION"

	if [ "$upgrade" = yes ]; then
		say "Upgraded to v$VERSION and started."
	else
		# The main agent is a control directory holding its config.json, which
		# the daemon admits within a second.
		if ! { install -d -m 700 -o root -g root /etc/agent/agents/main &&
			printf '{"provider":"%s","model":"%s"}\n' "$provider" "$model" >/etc/agent/agents/main/.config.json &&
			mv /etc/agent/agents/main/.config.json /etc/agent/agents/main/config.json; }; then
			die "the harness is running, but creating the main agent failed (see above); once the cause is fixed, write {\"provider\":\"$provider\",\"model\":\"$model\"} to /etc/agent/agents/main/config.json"
		fi
		say "Installed v$VERSION. Say hello: bot \"Hello. What can you do?\""
		say "  More: https://github.com/SEAN-7/bot#talk-to-it. /etc/agent/agents/main/ERROR says why if it does not start."
	fi
}

main "$@"
