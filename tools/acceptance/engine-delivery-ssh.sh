#!/usr/bin/env bash
set -euo pipefail
umask 077
fixture=$(mktemp -d)
cleanup() {
  if sudo test -s "$fixture/sshd.pid"; then sudo kill "$(sudo cat "$fixture/sshd.pid")" || true; fi
  rm -rf -- "$fixture"
}
trap cleanup EXIT
ssh-keygen -q -t ed25519 -N '' -f "$fixture/host"
ssh-keygen -q -t ed25519 -N '' -f "$fixture/client"
export TEST_ENGINE_SSH_KEY="$fixture/client"
TEST_ENGINE_SSH_PORT=$(node -e "const s=require('net').createServer();s.listen(0,'127.0.0.1',()=>{console.log(s.address().port);s.close()})")
TEST_ENGINE_SSH_FINGERPRINT=$(ssh-keygen -lf "$fixture/host.pub" | awk '{print $2}')
export TEST_ENGINE_SSH_PORT TEST_ENGINE_SSH_FINGERPRINT
cat >"$fixture/sshd.conf" <<EOF
ListenAddress 127.0.0.1
Port $TEST_ENGINE_SSH_PORT
HostKey $fixture/host
PidFile $fixture/sshd.pid
AuthorizedKeysFile $fixture/client.pub
AllowUsers $USER
PubkeyAuthentication yes
AuthenticationMethods publickey
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM yes
StrictModes no
AllowTcpForwarding local
AllowStreamLocalForwarding local
ForceCommand internal-sftp
Subsystem sftp internal-sftp
EOF
sudo install -d -m 0755 /run/sshd
sudo /usr/sbin/sshd -E "$fixture/sshd.log" -f "$fixture/sshd.conf"
if ! node --test --test-name-pattern='live Engine builds' apps/api/dist/tests/docker-engine-delivery.test.js; then
  sudo awk '/denied|refused|connect failed|Permission denied|subsystem request/' "$fixture/sshd.log"
  exit 1
fi
