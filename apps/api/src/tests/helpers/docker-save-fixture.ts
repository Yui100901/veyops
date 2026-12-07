import { createHash } from 'node:crypto';

export function sha256(data: Buffer) {
  return createHash('sha256').update(data).digest('hex');
}

export function tarFixture(entries: [string, Buffer, string?][]) {
  const parts: Buffer[] = [];
  for (const [name, content, type = '0'] of entries) {
    const header = Buffer.alloc(512);
    header.write(name, 0, 100);
    header.write('0000644', 100);
    header.write('0000000', 108);
    header.write('0000000', 116);
    header.write(content.length.toString(8).padStart(11, '0'), 124);
    header.write('00000000000', 136);
    header.fill(32, 148, 156);
    header.write(type, 156, 1);
    header.write('ustar', 257);
    header.write('00', 263);
    const sum = header.reduce((n, b) => n + b, 0);
    header.write(sum.toString(8).padStart(6, '0') + '\0 ', 148);
    parts.push(header, content, Buffer.alloc((512 - (content.length % 512)) % 512));
  }
  parts.push(Buffer.alloc(1024));
  return Buffer.concat(parts);
}

export function dockerSaveFixture(tags = ['example/app:v1'], architecture = 'amd64') {
  const layer = tarFixture([['hello.txt', Buffer.from('hello')]]);
  const config = Buffer.from(
    JSON.stringify({
      os: 'linux',
      architecture,
      rootfs: { type: 'layers', diff_ids: ['sha256:' + sha256(layer)] },
    }),
  );
  const hash = sha256(config);
  const layerName = sha256(layer) + '/layer.tar';
  const manifest = [{ Config: hash + '.json', RepoTags: tags, Layers: [layerName] }];
  const entries: [string, Buffer][] = [
    ['manifest.json', Buffer.from(JSON.stringify(manifest))],
    [hash + '.json', config],
    [layerName, layer],
  ];
  return { archive: tarFixture(entries), imageId: 'sha256:' + hash, entries, manifest };
}
