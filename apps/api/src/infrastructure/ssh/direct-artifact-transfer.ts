import { ConflictException } from '@nestjs/common';
import { randomBytes } from 'node:crypto';
import { isIP } from 'node:net';
import { posix } from 'node:path';
import { shellQuote } from '../../modules/pipelines/pipeline.validation';
import type { SshService, SshTarget } from './ssh.service';

const timeout = 300;
// Only fixed code and the private configuration filename appear in the shell command.
// Both peers recover the short-lived PSK from their own owner-only SFTP file, then unlink it.
const transferProgram = String.raw`
'use strict';
const fs = require('node:fs');
const tls = require('node:tls');
const { createHash } = require('node:crypto');
const { Transform } = require('node:stream');
const { pipeline } = require('node:stream/promises');
const [, mode, file] = process.argv;
const config = JSON.parse(fs.readFileSync(file, 'utf8'));
fs.unlinkSync(file);
if (!/^[a-f0-9]{64}$/.test(config.key)) process.exit(1);
const psk = Buffer.from(config.key, 'hex');
const identity = 'veyops-artifact';
const cipher = 'ECDHE-PSK-CHACHA20-POLY1305';
const options = { minVersion: 'TLSv1.2', maxVersion: 'TLSv1.2', ciphers: cipher };

async function receive() {
  await new Promise((resolve, reject) => {
    const peers = new Set();
    let active = false;
    const finish = (error) => {
      clearTimeout(deadline);
      server.close();
      for (const peer of peers) peer.destroy();
      if (error) reject(error); else resolve();
    };
    const server = tls.createServer({
      ...options, handshakeTimeout: 4000,
      pskCallback: (_peer, clientIdentity) => clientIdentity === identity ? psk : undefined,
    }, (peer) => {
      if (active || peer.getCipher().name !== cipher) { peer.destroy(); return; }
      active = true;
      server.close();
      peer.disableRenegotiation();
      peer.setTimeout(20000, () => peer.destroy(new Error('upload idle')));
      let size = 0;
      const checksum = createHash('sha256');
      const verify = new Transform({
        transform(chunk, _encoding, done) {
          size += chunk.length;
          if (size > config.sizeBytes) { done(new Error('upload exceeds approved size')); return; }
          checksum.update(chunk);
          done(null, chunk);
        },
        flush(done) {
          done(size === config.sizeBytes && checksum.digest('hex') === config.checksum
            ? undefined : new Error('upload does not match its receipt'));
        },
      });
      pipeline(peer, verify, fs.createWriteStream(config.payload, { flags: 'wx', mode: 0o600 }))
        .then(() => finish(), finish);
    });
    const deadline = setTimeout(() => finish(new Error('upload deadline')), ${timeout}000);
    server.maxConnections = 4;
    server.on('connection', (peer) => {
      peers.add(peer);
      peer.once('close', () => peers.delete(peer));
    });
    const announce = () => {
      process.stdout.write('READY:' + server.address().port + '\n');
    };
    server.on('error', (error) => {
      if (config.family !== 0 || !['EAFNOSUPPORT', 'EADDRNOTAVAIL'].includes(error.code)) {
        finish(error); return;
      }
      config.family = 4;
      server.listen({ port: 0, host: '0.0.0.0' }, announce);
    });
    server.listen({ port: 0, host: config.family === 4 ? '0.0.0.0' : '::' }, announce);
  });
}

async function send() {
  // The exclusively configured ECDHE-PSK suite authenticates both peers via this one-time
  // key. There is no certificate to validate and no certificate-based cipher can be used.
  const socket = tls.connect({
    ...options, host: config.host, port: config.port, rejectUnauthorized: false,
    pskCallback: () => ({ psk, identity }),
  });
  const deadline = setTimeout(() => socket.destroy(new Error('handshake deadline')), 4000);
  try {
    await new Promise((resolve, reject) => {
      socket.once('error', reject);
      socket.once('secureConnect', () => {
        if (socket.getCipher().name === cipher) resolve();
        else socket.destroy(new Error('unexpected cipher'));
      });
    });
    clearTimeout(deadline);
    socket.disableRenegotiation();
    socket.setTimeout(20000, () => socket.destroy(new Error('download idle')));
    await pipeline(fs.createReadStream(config.payload), socket);
  } finally {
    clearTimeout(deadline);
    socket.destroy();
  }
}

(mode === 'receive' ? receive() : send()).catch(async () => {
  if (mode === 'receive') await fs.promises.rm(config.payload, { force: true }).catch(() => {});
  process.exitCode = 1;
});
`;

interface ArchiveEndpoint {
  target: SshTarget;
  path: string;
}
interface ArchiveReceipt {
  checksum: string;
  sizeBytes: number;
}

const run = (script: string) => 'bash -c ' + shellQuote('set -euo pipefail\n' + script);
const protocol = (mode: 'receive' | 'send', file: string) =>
  `node -e ${shellQuote(transferProgram)} -- ${mode} ${shellQuote(file)}`;

/** Return false on unavailable direct transport. The caller then relays the same verified archive. */
export async function transferArtifactDirect(
  ssh: SshService,
  source: ArchiveEndpoint,
  destination: ArchiveEndpoint,
  receipt: ArchiveReceipt,
  signal: AbortSignal,
) {
  signal.throwIfAborted();
  const parent = posix.dirname(destination.path);
  const sourceConfig = posix.join(posix.dirname(source.path), '.direct-send.json');
  let incoming: string | undefined;
  const receiverController = new AbortController();
  const receiverSignal = AbortSignal.any([signal, receiverController.signal]);
  let receiving: Promise<unknown> | undefined;
  let sending: Promise<unknown> | undefined;
  let senderConfigured = false;
  try {
    try {
      let output = '';
      const stage = await ssh.execute(
        destination.target,
        run(
          [
            'command -v node >/dev/null',
            'umask 077',
            `parent=${shellQuote(parent)}`,
            `archive=${shellQuote(destination.path)}`,
            '[[ "$(realpath -e -- "$parent")" == "$parent" && ! -e "$archive" && ! -L "$archive" ]]',
            'mktemp -d "$parent/.arrival-XXXXXXXX"',
          ].join('\n'),
        ),
        {
          timeout: 15,
          signal,
          onData: (chunk, stream) => {
            if (stream === 'stdout' && output.length < 4096) output += chunk;
          },
        },
      );
      const directory = output.trim();
      if (
        stage.exitCode !== 0 ||
        posix.dirname(directory) !== parent ||
        !/^\.arrival-[A-Za-z0-9]{8}$/.test(posix.basename(directory))
      )
        return false;
      incoming = directory;
      const key = randomBytes(32).toString('hex');
      const receiverConfig = posix.join(incoming, 'receive.json');
      const payload = posix.join(incoming, 'archive');
      await ssh.uploadContent(
        destination.target,
        JSON.stringify({
          key,
          payload,
          ...receipt,
          family: isIP(destination.target.host),
        }),
        receiverConfig,
        { timeout: 15, signal, mode: 0o600 },
      );
      let reportPort: (port: number) => void = () => undefined;
      const ready = new Promise<number>((resolve) => {
        reportPort = resolve;
      });
      let response = '';
      receiving = ssh
        .execute(destination.target, protocol('receive', receiverConfig), {
          timeout: timeout + 10,
          signal: receiverSignal,
          onData: (chunk, stream) => {
            if (stream !== 'stdout' || response.length > 64) return;
            response += chunk;
            const port = Number(/^READY:(\d{1,5})\n$/.exec(response)?.[1]);
            if (port >= 1 && port <= 65_535) reportPort(port);
          },
        })
        .then((result) => {
          if (result.exitCode !== 0) throw new Error('direct receiver failed');
        });
      let readyTimer: ReturnType<typeof setTimeout> | undefined;
      let port: number;
      try {
        port = await Promise.race([
          ready,
          receiving.then(() => {
            throw new Error('direct receiver closed');
          }),
          new Promise<never>((_, reject) => {
            readyTimer = setTimeout(
              () => reject(new Error('direct receiver startup deadline')),
              8000,
            );
          }),
        ]);
      } finally {
        clearTimeout(readyTimer);
      }
      senderConfigured = true;
      await ssh.uploadContent(
        source.target,
        JSON.stringify({
          key,
          host: destination.target.host,
          port,
          payload: source.path,
        }),
        sourceConfig,
        { timeout: 15, signal, mode: 0o600 },
      );
      sending = ssh
        .execute(source.target, protocol('send', sourceConfig), {
          timeout,
          signal: receiverSignal,
        })
        .then(({ exitCode }) => {
          if (exitCode !== 0) throw new Error('direct sender failed');
        });
      await Promise.all([receiving, sending]);
    } catch {
      signal.throwIfAborted();
      return false;
    }

    // Move only a fully authenticated, verified receipt into the consumer's original path.
    // A lost reply here may mean the link exists. Do not treat that as relayable.
    const published = await ssh.execute(
      destination.target,
      run(
        [
          `file=${shellQuote(posix.join(incoming, 'archive'))}`,
          `archive=${shellQuote(destination.path)}`,
          `parent=${shellQuote(parent)}`,
          '[[ "$(realpath -e -- "$parent")" == "$parent" && -f "$file" && ! -L "$file" ]]',
          `[[ "$(stat -c '%s' -- "$file")" == ${shellQuote(String(receipt.sizeBytes))} ]]`,
          'checksum=$(sha256sum < "$file")',
          '[[ "${checksum%% *}" == ' + shellQuote(receipt.checksum) + ' ]]',
          'ln -T -- "$file" "$archive"',
        ].join('\n'),
      ),
      { timeout, signal },
    );
    if (published.exitCode !== 0) throw new ConflictException('无法提交目标端已校验的产物归档');
    return true;
  } finally {
    receiverController.abort();
    await Promise.allSettled([receiving, sending]);
    await Promise.all([
      senderConfigured &&
        ssh
          .execute(source.target, `rm -f -- ${shellQuote(sourceConfig)}`, { timeout: 15 })
          .catch(() => undefined),
      incoming &&
        ssh
          .execute(
            destination.target,
            run(
              [
                `rm -f -- ${shellQuote(posix.join(incoming, 'receive.json'))} ${shellQuote(posix.join(incoming, 'archive'))}`,
                `rmdir -- ${shellQuote(incoming)}`,
              ].join('\n'),
            ),
            { timeout: 15 },
          )
          .catch(() => undefined),
    ]);
  }
}
