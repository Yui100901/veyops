import { createHash } from 'node:crypto';

export function composeEngineFixture(imageId: string) {
  const containers = new Map<string, { project: string; reference: string }>();
  return {
    up(command: string) {
      if (!command.includes('up -d --no-build')) return;
      const project = /--project-name '([^']+)'/.exec(command)?.[1];
      const reference = /VEYOPS_IMAGE='([^']+)'/.exec(command)?.[1];
      if (!project || !reference) throw Error('fixture is missing Compose project or image');
      const id = createHash('sha256').update(project).digest('hex');
      containers.set(id, { project, reference });
    },
    read(path: string) {
      if (path.startsWith('/containers/json?')) {
        const filter = JSON.parse(new URL('http://fixture' + path).searchParams.get('filters')!);
        return [...containers.entries()]
          .filter(([, c]) => filter.label?.includes('com.docker.compose.project=' + c.project))
          .map(([Id]) => ({ Id }));
      }
      if (path.startsWith('/containers/')) {
        const Id = path.split('/')[2]!;
        const c = containers.get(Id);
        if (!c) throw Error('unknown fixture container');
        return {
          Id,
          Name: '/' + c.project + '-web-1',
          Image: imageId,
          Config: {
            Image: c.reference,
            Labels: {
              'com.docker.compose.project': c.project,
              'com.docker.compose.service': 'web',
              'com.docker.compose.oneoff': 'False',
            },
          },
          State: { Running: true, Status: 'running', ExitCode: 0 },
        };
      }
    },
  };
}
