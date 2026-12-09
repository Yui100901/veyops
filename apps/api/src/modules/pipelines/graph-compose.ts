import { BadRequestException } from '@nestjs/common';
import {
  composeImageVariable,
  parseComposeTemplate,
} from '../service-configs/compose-template-reference';

function record(value: unknown): Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value))
    throw new BadRequestException('Compose 模板须为有效的对象配置');
  return value as Record<string, unknown>;
}

export function assertGraphCompose(text: string, imageBindings?: Record<string, string>) {
  const { compose, services } = parseComposeTemplate(
    text,
    imageBindings && Object.keys(imageBindings),
  );
  if (
    imageBindings &&
    services.some(({ image }) => {
      const variable = composeImageVariable(image);
      return !variable || !Object.hasOwn(imageBindings, variable);
    })
  )
    throw new BadRequestException('多镜像 Compose 中每个服务都须引用本次确认的镜像变量');
  for (const key of ['include', 'configs', 'secrets']) {
    if (compose[key]) throw new BadRequestException('图内 Compose 模板须自包含，请检查 ' + key);
  }
  const volumes = new Set(Object.keys(compose.volumes ? record(compose.volumes) : {}));
  for (const group of ['volumes', 'networks']) {
    for (const [name, value] of Object.entries(record(compose[group] ?? {}))) {
      if (value == null) continue;
      const resource = record(value);
      const key = ['external', 'name', 'driver_opts'].find((field) => resource[field]);
      if (key)
        throw new BadRequestException(
          '图内 Compose 模板资源须使用发布项目自己的命名空间：' + group + '.' + name + '.' + key,
        );
    }
  }
  for (const [name, entry] of Object.entries(record(compose.services))) {
    const service = record(entry),
      path = 'services.' + name;
    const blocked = [
      'container_name',
      'extends',
      'env_file',
      'build',
      'privileged',
      'use_api_socket',
      'devices',
      'volumes_from',
      'network_mode',
      'pid',
      'ipc',
    ].find((key) =>
      ['privileged', 'use_api_socket'].includes(key)
        ? service[key] !== undefined && service[key] !== false
        : Boolean(service[key]),
    );
    if (blocked)
      throw new BadRequestException(
        'Compose 模板包含发布命名空间外的资源或依赖文件：' + path + '.' + blocked,
      );
    if (service.volumes !== undefined && !Array.isArray(service.volumes))
      throw new BadRequestException('Compose 卷须使用本发布声明的命名卷：' + path + '.volumes');
    for (const [index, mount] of (Array.isArray(service.volumes)
      ? service.volumes
      : []
    ).entries()) {
      if (typeof mount === 'string') {
        const [source, target] = mount.split(':');
        if (target && (!source || !volumes.has(source)))
          throw new BadRequestException(
            'Compose 仅可挂载本发布声明的命名卷：' + path + '.volumes.' + index,
          );
        continue;
      }
      const config = record(mount);
      if (
        config.type !== 'tmpfs' &&
        (config.type !== 'volume' ||
          typeof config.source !== 'string' ||
          !volumes.has(config.source))
      )
        throw new BadRequestException(
          'Compose 仅可挂载本发布声明的命名卷：' + path + '.volumes.' + index,
        );
    }
  }
}
