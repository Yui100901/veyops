type ServerResourceLocation = {
  serverId?: string;
  groupId?: string;
  panel?: 'metrics';
  projectId?: string;
  returnPath?: string;
};

function resourceReturn(projectId?: string, path?: string) {
  if (path && /^\/servers\?comparison=[a-f0-9-]{36}$/i.test(path)) return path;
  if (!projectId || !path) return undefined;
  const match =
    /^\/projects\/([\w-]+)(?:\/(?:execution-graph|artifacts|delivery|configuration))?(?:\?[^#]*)?$/.exec(
      path,
    );
  const taskRun = /^\/tasks\/flows\/([\w-]+)\/[\w-]+(?:\?[^#]*)?$/.exec(path);
  return match?.[1] === projectId || taskRun?.[1] === projectId ? path : undefined;
}

export function readServerResourceLocation(search?: string): ServerResourceLocation {
  const params = new URLSearchParams(search);
  const projectId = params.get('projectId') || undefined;
  return {
    serverId: params.get('serverId') || undefined,
    groupId: params.get('groupId') || undefined,
    panel: params.get('panel') === 'metrics' ? 'metrics' : undefined,
    projectId,
    returnPath: resourceReturn(projectId, params.get('returnPath') || undefined),
  };
}

export function serverResourceHref(location: ServerResourceLocation) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries({
    ...location,
    returnPath: resourceReturn(location.projectId, location.returnPath),
  })) {
    if (value) params.set(key, value);
  }
  return `#/servers${params.size ? '?' + params : ''}`;
}
