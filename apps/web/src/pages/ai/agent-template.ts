export type TemplateRequest = { projectId: string; prompt: string };

// The composer receives selections, never script bodies, variables, tokens
// or callbacks. Sending is always a separate user action.
function picked(raw: unknown, keys: string[]) {
  if (!raw || typeof raw !== 'object') return {};
  return Object.fromEntries(
    Object.entries(raw).filter(
      ([key, value]) =>
        keys.includes(key) &&
        ((typeof value === 'string' && value !== '') ||
          (Array.isArray(value) && value.length && value.every((v) => typeof v === 'string'))),
    ),
  );
}

export function askForTemplate(
  projectId: string,
  templateId: string,
  args: Record<string, unknown> = {},
) {
  const selected: Record<string, unknown> = picked(args, [
    'repositoryId',
    'serviceId',
    'serverIds',
    'artifactIds',
    'environmentSetIds',
  ]);
  function sources(raw: unknown) {
    const ref = picked(raw, ['kind', 'value']);
    return ref.kind && ref.value ? { ref } : {};
  }
  if (selected.repositoryId) Object.assign(selected, sources(args.ref));
  if (Array.isArray(args.additionalSources) && args.additionalSources.length)
    selected.additionalSources = args.additionalSources.map((entry) => ({
      ...picked(entry, ['repositoryId']),
      ...sources(entry?.ref),
    }));
  if (Array.isArray(args.artifactInputs) && args.artifactInputs.length)
    selected.artifactInputs = args.artifactInputs.map((entry) =>
      picked(entry, ['artifactDefinitionId', 'artifactId', 'source']),
    );
  if (Array.isArray(args.downstream) && args.downstream.length)
    selected.downstream = args.downstream.map((entry) =>
      picked(entry, ['serverIds', 'serviceId', 'artifactSlugs']),
    );
  if (Array.isArray(args.triggers) && args.triggers.length)
    selected.triggers = args.triggers.map((entry) =>
      picked(entry, [
        'kind',
        'name',
        'upstreamFlowId',
        'upstreamStatus',
        'repositoryId',
        'ref',
        'cron',
        'cronMode',
        'timeZone',
        'webhookProtocol',
        'tagPattern',
      ]),
    );
  const prompt =
    templateId === 'CUSTOM'
      ? '请仅分析项目 ' +
        projectId +
        ' 中的自定义模板「' +
        String(args.templateName ?? '') +
        '」。根据可见资源建议如何填参，未核实的内容请注明。'
      : '按内置模板「' +
        templateId +
        '」为项目 ' +
        projectId +
        ' 起草执行链。保留画布已选资源，结合仓库和项目配置补齐命令，列出待确认项。仅生成草稿。\n画布已选参数 ' +
        JSON.stringify(selected) +
        '\n';
  window.dispatchEvent(
    new CustomEvent<TemplateRequest>('veyops:open-agent', { detail: { projectId, prompt } }),
  );
}
