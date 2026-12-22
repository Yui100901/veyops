// Read-only, in-memory inventory. The only output used by the project
// template dialog is an ID from its existing built-in catalog.
export const inventoryFields = [
  ['job', '作业代号', 'site-check'],
  ['repo', '仓库代号', 'team/site'],
  ['branch', '分支或标签', 'main'],
  ['directory', '工作区内目录', 'site/frontend'],
  ['tools', '工具与版本', 'Node 22, npm 11'],
  ['dependencies', '脚本依赖名称', 'make, tar, curl'],
  ['parameters', '参数名及类型', 'FLAVOR:SELECT, FAST:BOOLEAN'],
  ['upstream', '上游作业代号', '不依赖时留空'],
  ['output', '产物标识及相对路径', 'site, site/dist'],
  ['targets', '构建机和目标代号', 'build-a, test-b'],
  ['checks', '测试与业务检查名称', 'unit, readiness'],
  ['plugins', '另需核对的插件行为', '无额外插件时留空'],
] as const;
export const inventoryChoices = {
  trigger: ['触发来源', ['手动', 'Gitea 推送', '定时或轮询', '已有上游成功', '插件事件']],
  layout: [
    '交付方式',
    ['只构建', '同机构建和部署', '跨机交付', '多路交付', '使用已有上游产物', '历史版本部署'],
  ],
  credential: ['凭据用途', ['无', '仓库只读', '仓库只读与构建依赖', '脚本或部署凭据', '插件托管']],
  platform: ['执行环境', ['Linux', 'Windows 原生', '其他或待核对']],
  concurrency: ['并发要求', ['串行排队', '允许并行', '只保留最新', '需人工核对']],
  artifact: ['产物类型', ['无', '文件', '目录', 'Docker 镜像']],
  effect: ['部署副作用', ['无', '切换文件或目录', '服务更新', '数据变更或其他']],
  recovery: ['恢复方式', ['重新构建', '选择历史产物', '人工恢复', '尚未确认']],
  notice: ['结果通知', ['站内失败和恢复', '站内全部结果', '第三方渠道', '无']],
} as const;

export type Inventory = Record<(typeof inventoryFields)[number][0], string> & {
  [K in keyof typeof inventoryChoices]: (typeof inventoryChoices)[K][1][number];
};
export const blankInventory: Inventory = {
  job: '',
  repo: '',
  branch: '',
  directory: '',
  tools: '',
  dependencies: '',
  parameters: '',
  upstream: '',
  output: '',
  targets: '',
  checks: '',
  plugins: '',
  trigger: '手动',
  layout: '只构建',
  credential: '无',
  platform: 'Linux',
  concurrency: '串行排队',
  artifact: '无',
  effect: '无',
  recovery: '尚未确认',
  notice: '无',
};
export const simpleJob: Inventory = {
  ...blankInventory,
  job: 'site-check',
  repo: 'pilot/site-check',
  branch: 'main',
  directory: 'site-check',
  tools: 'Python 3.12, Git 2.56',
  dependencies: 'sh, python3',
  output: 'site, site-check/out/index.html',
  targets: 'build-a',
  checks: 'render, title',
  trigger: 'Gitea 推送',
  credential: '仓库只读',
  artifact: '文件',
  notice: '站内失败和恢复',
  recovery: '重新构建',
};
export const distributionJob: Inventory = {
  ...simpleJob,
  job: 'catalog-package',
  repo: 'pilot/catalog-package',
  directory: 'catalog-package',
  parameters: 'FLAVOR:SELECT, VERBOSE:BOOLEAN',
  dependencies: 'sh, python3, install',
  checks: 'unit, catalog-ready',
  targets: 'build-a, test-b',
  output: 'catalog, catalog-package/out/catalog.json',
  layout: '跨机交付',
  effect: '切换文件或目录',
  recovery: '选择历史产物',
  trigger: '手动',
};

const templates = {
  只构建: 'BUILD_ONLY',
  同机构建和部署: 'BUILD_DEPLOY',
  跨机交付: 'BUILD_DISTRIBUTE',
  多路交付: 'SPLIT_DEPLOY',
  使用已有上游产物: 'FROM_UPSTREAM',
  历史版本部署: 'HISTORY_DEPLOY',
} as const;

export function inventoryError(v: Inventory) {
  const builds = v.layout !== '使用已有上游产物' && v.layout !== '历史版本部署';
  if (
    !v.job.trim() ||
    !v.targets.trim() ||
    (builds && (!v.repo.trim() || !v.branch.trim() || !v.tools.trim() || !v.directory.trim()))
  )
    return '请填写作业、主机代号和构建所需的仓库、版本、目录及工具。';
  for (const [name, label] of inventoryFields) {
    const value = v[name].trim();
    if (!value) continue;
    if (
      value.length > 160 ||
      !/^[\p{L}\p{N}._,，/ +:-]+$/u.test(value) ||
      value.includes('..') ||
      value.includes('//') ||
      value.startsWith('/') ||
      /private key|password|token|secret|(?:^|\s)s(?:sh|udo)\s|[a-z0-9_-]{36}/i.test(value)
    )
      return label + '只填简短的脱敏名称。请移除地址、凭据、命令和绝对路径。';
  }
  const parameters = v.parameters.trim() ? v.parameters.split(/[,，]/).map((p) => p.trim()) : [];
  const keys = parameters.map((p) => p.split(':')[0]);
  if (
    parameters.length > 12 ||
    new Set(keys).size !== keys.length ||
    keys.some(
      (k) =>
        /^(VEYOPS_|LD_|DYLD_|BASH_|GIT_|SSH_|BUNDLE_|NPM_CONFIG_)/i.test(k) ||
        [
          'PATH',
          'HOME',
          'IFS',
          'ENV',
          'CDPATH',
          'TMPDIR',
          'USER',
          'SHELL',
          'PWD',
          'OLDPWD',
          'SHELLOPTS',
          'BASHOPTS',
          'PS4',
          'NODE_OPTIONS',
          'PYTHONPATH',
          'PYTHONSTARTUP',
          'RUBYOPT',
          'PERL5OPT',
          'JAVA_TOOL_OPTIONS',
          'WORKSPACEARTIFACTID',
          'CONDITIONVALUE',
        ].includes(k.toUpperCase()),
    ) ||
    parameters.some((p) => !/^[a-zA-Z_][a-zA-Z0-9_]{0,63}:(TEXT|BOOLEAN|SELECT)$/.test(p))
  )
    return '参数请逐项填写不重复的名称与 TEXT、BOOLEAN 或 SELECT 类型，不填值，不使用系统保留名。';
  if ((v.trigger === '已有上游成功' || v.layout === '使用已有上游产物') && !v.upstream.trim())
    return '请填写需要重新绑定的上游作业代号。';
  if (v.layout === '只构建' && v.effect !== '无') return '有部署副作用时请核对交付方式。';
  if (
    ((!builds || v.layout === '跨机交付' || v.layout === '多路交付') && v.artifact === '无') ||
    (v.artifact !== '无' && !v.output.trim())
  )
    return '跨机或独立交付需要产物，请填写类型、标识及相对路径。';
  return '';
}

type Disposition = '可复用' | '重新绑定' | '人工改写' | '暂不支持';
export interface InventoryRow {
  name: string;
  status: Disposition;
  detail: string;
}
export function mapInventory(v: Inventory) {
  const rows: InventoryRow[] = [];
  function add(name: string, status: Disposition, detail: string) {
    rows.push({ name, status, detail });
  }
  const id = templates[v.layout];
  const builds = id !== 'HISTORY_DEPLOY' && id !== 'FROM_UPSTREAM';
  if (builds)
    add(
      '仓库与版本',
      '重新绑定',
      `${v.repo} · ${v.branch}。从项目选择仓库与引用，实际提交读取 VEYOPS_GIT_COMMIT_SHA。`,
    );
  else
    add(
      '版本来源',
      '重新绑定',
      id === 'HISTORY_DEPLOY'
        ? '从授权历史选择已验证产物，保留原始提交。'
        : '使用上游登记的同一产物，不在下游重复检出。',
    );
  add(
    '触发来源',
    v.trigger === '插件事件' ? '暂不支持' : v.trigger === '手动' ? '可复用' : '重新绑定',
    v.trigger === 'Gitea 推送'
      ? 'Gitea 签名 Hook 单独配置。用 VEYOPS_TRIGGER_EVENT_ID 和 VEYOPS_TRIGGER_COMMIT_SHA 定位投递，核对实际检出。'
      : v.trigger === '插件事件'
        ? '列出插件事件语义并人工评估，暂缓切换。'
        : v.trigger + '。检查时区、重复投递和入口权限，规则保持暂停。',
  );
  if (v.upstream)
    add(
      '上游',
      '重新绑定',
      v.upstream + ' · 选择原生上游及成功事件，核对 VEYOPS_UPSTREAM_RUN_ID 和产物定义。',
    );
  if (v.parameters)
    add(
      '参数',
      '人工改写',
      v.parameters +
        ' · 在开始节点逐项配置类型、可选值、默认值和是否暴露。检查变量重名，禁止密钥参数。',
    );
  add(
    '凭据用途',
    v.credential === '插件托管' ? '暂不支持' : v.credential === '无' ? '可复用' : '重新绑定',
    v.credential + '。仓库读取、主机登录及脚本凭据分别授权，构建按入口、节点和目标复核。',
  );
  if (builds)
    add(
      '工作目录',
      '人工改写',
      v.directory + ' · 按 VEYOPS_WORKSPACE 和 VEYOPS_GIT_1_DIRECTORY 计算路径，逐条审核脚本。',
    );
  add(
    '执行环境',
    v.platform === 'Linux' ? '可复用' : '暂不支持',
    [v.platform, v.tools, v.dependencies].filter(Boolean).join(' · ') +
      '。在目标机核对实际版本、权限和非交互环境。',
  );
  add(
    '并发',
    v.concurrency === '需人工核对' ? '人工改写' : '可复用',
    v.concurrency +
      ' · ' +
      {
        串行排队: 'FIFO',
        允许并行: 'PARALLEL',
        只保留最新: 'LATEST',
        需人工核对: '先确定排队范围',
      }[v.concurrency] +
      '。部署目标另设写入保护。',
  );
  if (v.artifact !== '无')
    add(
      '产物',
      '重新绑定',
      v.artifact +
        ' · ' +
        v.output +
        '。按项目定义选择产物，部署使用对应的 VEYOPS_ARTIFACT_ 变量。',
    );
  add(
    '目标与副作用',
    '重新绑定',
    v.targets + ' · ' + v.effect + '。先选隔离机，核对指纹、执行权和独立审批人。',
  );
  if (v.effect !== '无')
    add(
      '部署',
      '人工改写',
      '写入命令单独复核，先配置目标互斥、业务检查和历史版本恢复入口，禁止双写。',
    );
  add(
    '检查与恢复',
    '人工改写',
    (v.checks || '待补充') +
      ' · ' +
      v.recovery +
      '。检查失败须返回非零退出码。用 VEYOPS_RUN_ID 定位本次运行。',
  );
  add(
    '通知',
    v.notice === '第三方渠道' ? '暂不支持' : v.notice === '无' ? '可复用' : '重新绑定',
    v.notice + '。核对订阅人能否查看入口历史，第三方渠道需单独评估。',
  );
  if (v.plugins.trim())
    add('其他插件', '暂不支持', v.plugins + '。保留旧作业，逐项核实等效能力及人工替代。');
  return { id, rows };
}
