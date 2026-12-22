#!/bin/sh
# Run only on a fresh, dedicated image builder, from a clean public checkout.
set -eu
cd "$(dirname "$0")/../.."
test "$(id -u)" = 0
test ! -e /etc/agent
test ! -e /var/lib/agent
test ! -e /home/agent-1
test -z "$(git status --porcelain)"
for tool in setfacl loginctl iptables crontab go git ssh-keygen; do command -v "$tool"; done
ssh-keygen -lf "$1"
install -d -m 700 /opt/bot
install -m 600 "$1" /opt/bot/gateway.pub
(cd website && go build -o /opt/bot/cloud ./cloud)
(cd bot && go build -o /usr/local/bin/agent ./cmd/agent
 for provider in anthropic openai; do
    go build -o "/opt/bot/plugin-$provider" "./plugins/$provider"
 done)
useradd --system --no-create-home --home-dir / --shell /usr/sbin/nologin --user-group agent-provider
install -d -m 711 /etc/agent
install -d -m 700 /etc/agent/agents /etc/agent/credentials
install -d -m 750 -g agent-provider /etc/agent/plugins
install -d -m 755 /var/lib/agent /var/log/agent
git clone --no-local . /var/lib/agent/source
git -C /var/lib/agent/source remote remove origin
git config --system --add safe.directory /var/lib/agent/source
git rev-parse HEAD >/var/lib/agent/version
install -d /etc/ssh/sshd_config.d
cat >/etc/ssh/sshd_config.d/00-bot.conf <<'CONFIG'
PermitRootLogin forced-commands-only
AllowUsers root
PasswordAuthentication no
DisableForwarding yes
AuthorizedKeysFile /opt/bot/authorized_keys
CONFIG
printf 'restrict,command="/opt/bot/cloud worker" %s\n' "$(cat /opt/bot/gateway.pub)" >/opt/bot/authorized_keys
# Protect metadata even from persistent jobs started before the daemon.
cat >/etc/systemd/system/bot-metadata.service <<'UNIT'
[Unit]
Description=Restrict EC2 metadata to root
Before=systemd-user-sessions.service
[Service]
Type=oneshot
ExecStart=/usr/sbin/iptables -I OUTPUT -d 169.254.169.254 -m owner ! --uid-owner 0 -j REJECT
RemainAfterExit=yes
[Install]
WantedBy=multi-user.target
UNIT
install -d /etc/systemd/system/user@.service.d
cat >/etc/systemd/system/user@.service.d/bot.conf <<'UNIT'
[Unit]
Requires=bot-metadata.service
After=bot-metadata.service
UNIT
sed -n '/^\[Unit\]$/,/^UNIT$/{ /^UNIT$/d; p; }' bot/install.sh >/etc/systemd/system/agent.service
install -d /etc/systemd/system/agent.service.d
cp /etc/systemd/system/user@.service.d/bot.conf /etc/systemd/system/agent.service.d/bot.conf
systemctl daemon-reload
systemctl enable agent bot-metadata
