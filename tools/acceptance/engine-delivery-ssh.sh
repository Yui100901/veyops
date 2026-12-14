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
ssh-keygen -q -t ed25519 -N '' -f "$fixture/artifacts"
# Only the deletion fixture needs a shell. Delivery must still work with SFTP and socket forwarding alone.
printf 'command="internal-sftp" %s\n' "$(cat "$fixture/client.pub")" >"$fixture/authorized_keys"
cat "$fixture/artifacts.pub" >>"$fixture/authorized_keys"
export TEST_ENGINE_SSH_KEY="$fixture/client"
TEST_ENGINE_SSH_PORT=$(node -e "const s=require('net').createServer();s.listen(0,'127.0.0.1',()=>{console.log(s.address().port);s.close()})")
TEST_ENGINE_SSH_FINGERPRINT=$(ssh-keygen -lf "$fixture/host.pub" | awk '{print $2}')
export TEST_ENGINE_SSH_PORT TEST_ENGINE_SSH_FINGERPRINT
cat >"$fixture/sshd.conf" <<EOF
ListenAddress 127.0.0.1
Port $TEST_ENGINE_SSH_PORT
HostKey $fixture/host
PidFile $fixture/sshd.pid
AuthorizedKeysFile $fixture/authorized_keys
AllowUsers $USER
PubkeyAuthentication yes
AuthenticationMethods publickey
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM yes
StrictModes no
AllowTcpForwarding local
AllowStreamLocalForwarding local
Subsystem sftp internal-sftp
EOF
sudo install -d -m 0755 /run/sshd
sudo /usr/sbin/sshd -E "$fixture/sshd.log" -f "$fixture/sshd.conf"
if ! node --test --test-name-pattern='live Engine builds' apps/api/dist/tests/docker-engine-delivery.test.js; then
  sudo awk '/denied|refused|connect failed|Permission denied|subsystem request/' "$fixture/sshd.log"
  exit 1
fi
VEYOPS_ARTIFACT_TEST_HOST=127.0.0.1 \
VEYOPS_ARTIFACT_TEST_PORT="$TEST_ENGINE_SSH_PORT" \
VEYOPS_ARTIFACT_TEST_USER="$USER" \
VEYOPS_ARTIFACT_TEST_FINGERPRINT="$TEST_ENGINE_SSH_FINGERPRINT" \
VEYOPS_ARTIFACT_TEST_KEY="$fixture/artifacts" \
  node --test apps/api/dist/tests/remote-artifact-deletion.test.js
