import { BadRequestException, ConflictException } from '@nestjs/common';
import { IsArray, ArrayMaxSize, IsBoolean, IsString, Matches, MaxLength } from 'class-validator';
import { Readable } from 'node:stream';
import { posix } from 'node:path';
import { isIP } from 'node:net';
import { DockerEngine, readBytes } from '../../infrastructure/docker/engine';
import { containerPath } from '../../infrastructure/docker/containers';
import { inspectImage } from '../../infrastructure/docker/images';
import { openSource, protectSource } from '../config-files/config-file-source';

export class CreateContainerInput {
  @Matches(/^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$/) name!: string;
  @IsBoolean() start!: boolean;
  @IsArray()
  @ArrayMaxSize(32)
  @IsString({ each: true })
  @MaxLength(100, { each: true })
  ports!: string[];
  @IsArray()
  @ArrayMaxSize(16)
  @IsString({ each: true })
  @MaxLength(512, { each: true })
  volumes!: string[];
  @IsArray()
  @ArrayMaxSize(64)
  @IsString({ each: true })
  @MaxLength(4096, { each: true })
  env!: string[];
}

export function createSpec(input: CreateContainerInput, serverId: string, imageId: string) {
  const bindings: Record<string, { HostIp: string; HostPort: string }[]> = {};
  const usedPorts = new Set<string>();
  for (const port of input.ports) {
    const pair =
      /^(?:(?:([0-9.]+)|\[([0-9a-fA-F:]+)\]):)?(\d{1,5}):(\d{1,5})(?:\/(tcp|udp))?$/.exec(port);
    if (!pair)
      throw new BadRequestException('端口格式为 [监听地址:]宿主端口:容器端口[/tcp 或 /udp]');
    const [, ipv4, ipv6, hostPort, containerPort, protocol = 'tcp'] = pair;
    const address = ipv4 ?? ipv6 ?? '127.0.0.1';
    if (
      (ipv4 && isIP(ipv4) !== 4) ||
      (ipv6 && isIP(ipv6) !== 6) ||
      ![hostPort, containerPort].every((p) => Number(p) > 0 && Number(p) <= 65535)
    )
      throw new BadRequestException('监听地址或端口无效');
    const key = Number(containerPort) + '/' + protocol;
    const host = String(Number(hostPort));
    const portKey = address + '/' + host + '/' + protocol;
    if (usedPorts.has(portKey)) throw new BadRequestException('监听地址和端口重复');
    usedPorts.add(portKey);
    (bindings[key] ??= []).push({ HostIp: address, HostPort: host });
  }
  const destinations = new Set<string>();
  const mounts = input.volumes.map((line) => {
    const pair = /^([a-zA-Z0-9][a-zA-Z0-9_.-]*):(\/[^:\x00-\x1f]*)(?::(ro|rw))?$/.exec(line);
    if (
      !pair ||
      pair[2] === '/' ||
      posix.normalize(pair[2]!) !== pair[2] ||
      pair[2]!.endsWith('/') ||
      destinations.has(pair[2]!)
    )
      throw new BadRequestException('卷格式为 现有卷名:/容器目录[:ro 或 :rw]，挂载点须唯一');
    destinations.add(pair[2]!);
    return {
      Type: 'volume',
      Source: pair[1]!,
      Target: pair[2]!,
      ReadOnly: pair[3] === 'ro',
      VolumeOptions: { NoCopy: true },
    };
  });
  const keys = new Set<string>();
  for (const env of input.env) {
    const pair = /^([a-zA-Z_][a-zA-Z0-9_]*)=[^\x00\r\n]*$/.exec(env);
    if (!pair || keys.has(pair[1]!))
      throw new BadRequestException('环境变量应逐行填写 KEY=value，键名须唯一');
    keys.add(pair[1]!);
  }
  return {
    name: input.name,
    start: input.start,
    bindings,
    mounts,
    env: protectSource(
      'container-env:' + serverId + ':' + imageId + ':' + input.name,
      JSON.stringify(input.env),
    ),
  };
}
export async function createContainer(
  engine: DockerEngine,
  spec: ReturnType<typeof createSpec>,
  serverId: string,
  id: string,
  reference: string,
  taskId: string,
  log: (s: string) => void,
) {
  if ((await inspectImage(engine, reference))?.Id !== id)
    throw new ConflictException('源镜像已变化');
  for (const m of spec.mounts) {
    const vol = await engine.json<{
      Name: string;
      Driver: string;
      Options?: Record<string, string>;
    }>('/volumes/' + encodeURIComponent(m.Source));
    if (vol.Name !== m.Source || vol.Driver !== 'local' || Object.keys(vol.Options ?? {}).length)
      throw new ConflictException('请选择已存在的普通本地命名卷：' + m.Source);
  }
  const env = JSON.parse(
    openSource('container-env:' + serverId + ':' + id + ':' + spec.name, spec.env),
  );
  const body = {
    Image: id,
    Env: env,
    Labels: { 'io.veyops.create-task': taskId },
    ExposedPorts: Object.fromEntries(Object.keys(spec.bindings).map((k) => [k, {}])),
    HostConfig: { PortBindings: spec.bindings, Mounts: spec.mounts },
  };
  const response = await engine.stream(
    '/containers/create?' + new URLSearchParams({ name: spec.name }),
    'POST',
    Readable.from([JSON.stringify(body)]),
    { 'Content-Type': 'application/json' },
  );
  const path = containerPath(JSON.parse((await readBytes(response)).toString('utf8')).Id);
  log('已创建 ' + spec.name + ' · ' + path.slice('/containers/'.length) + '\n');
  if (spec.start) await readBytes(await engine.stream(path + '/start', 'POST'));
}
