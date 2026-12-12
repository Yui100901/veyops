const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const ts = require('typescript');
const { ModulesContainer } = require('@nestjs/core');
const { RequestMethod } = require('@nestjs/common');
const {
  PATH_METADATA,
  METHOD_METADATA,
  SSE_METADATA,
  HTTP_CODE_METADATA,
} = require('@nestjs/common/constants');
const { TaskHandlerRegistry } = require('../../apps/api/dist/modules/tasks/task-handler.registry');

function sources(directory) {
  return fs.readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const file = path.posix.join(directory, entry.name);
    if (entry.isDirectory()) return sources(file);
    return file.endsWith('.ts') && !file.endsWith('.test.ts') ? [file] : [];
  });
}

module.exports = function inventory(app) {
  const classes = new Map();
  const owners = new Map();
  const writers = new Map();
  const book = new Set();
  const modules = 'apps/api/src/modules';
  const coverage = require('./modules.json');
  assert.deepEqual(
    Object.keys(coverage).sort(),
    fs.readdirSync(modules).sort(),
    'module coverage changed',
  );
  for (const [name, tests] of Object.entries(coverage)) {
    assert.ok(tests.length, name);
    for (const test of tests)
      assert.ok(fs.existsSync('apps/api/src/tests/' + test + '.test.ts'), name + ': ' + test);
  }
  const files = sources(modules);
  const config = ts.readConfigFile('apps/api/tsconfig.json', ts.sys.readFile);
  const { options } = ts.parseJsonConfigFileContent(config.config, ts.sys, 'apps/api');
  const program = ts.createProgram(files, options);
  const checker = program.getTypeChecker();
  for (const file of files) {
    const code = program.getSourceFile(file);
    for (const item of code.statements) {
      if (!ts.isClassDeclaration(item) || !item.name) continue;
      const methods = new Map(
        item.members.filter(ts.isMethodDeclaration).map((m) => [m.name.getText(), m]),
      );
      const decorator = ts
        .getDecorators(item)
        ?.map((d) => d.expression)
        .find((d) => ts.isCallExpression(d) && d.expression.getText() === 'Controller');
      if (!decorator) continue;
      const arg = decorator.arguments[0];
      const paths = arg
        ? (ts.isArrayLiteralExpression(arg) ? arg.elements : [arg]).map((p) => p.text)
        : ['/'];
      const candidates = classes.get(item.name.text) || [];
      candidates.push({ file, methods, paths });
      classes.set(item.name.text, candidates);
    }
    function walk(node) {
      if (ts.isCallExpression(node) && ts.isPropertyAccessExpression(node.expression)) {
        const method = node.expression.name.text;
        const arg = node.arguments[0];
        if (method === 'register' && arg && ts.isObjectLiteralExpression(arg)) {
          const field = arg.properties.find((p) => p.name?.getText() === 'type');
          if (field && ts.isStringLiteralLike(field.initializer))
            owners.set(field.initializer.text, file);
        }
        if (['insertInto', 'updateTable', 'deleteFrom'].includes(method) && arg) {
          const type = checker.getTypeAtLocation(arg);
          const tables = ts.isStringLiteralLike(arg)
            ? [arg.text]
            : (type.isUnion() ? type.types : [type]).map((t) =>
                t.isStringLiteral() ? t.value : null,
              );
          assert.ok(tables.every(Boolean), 'unresolved table in ' + file + ': ' + arg.getText());
          for (const table of tables) {
            const key = [table, file].join('\t');
            if (!writers.has(key)) writers.set(key, new Set());
            writers.get(key).add(method);
          }
        }
      }
      if (ts.isTaggedTemplateExpression(node) && node.tag.getText().startsWith('sql')) {
        const sql = node.template.getText();
        for (const match of sql.matchAll(
          /\b(insert\s+into|update|delete\s+from)\s+([a-z_]+|\$\{[^}]+\})/gi,
        )) {
          if (!['set', 'skip', 'of'].includes(match[2].toLowerCase()))
            book.add(['raw-write', match[2], file, match[1].toUpperCase()].join('\t'));
        }
      }
      if (ts.isCallExpression(node) && node.expression.getText() === 'setInterval') {
        let owner = node.parent;
        while (owner && !ts.isMethodDeclaration(owner) && !ts.isFunctionDeclaration(owner))
          owner = owner.parent;
        book.add(['timer', file, owner?.name?.getText() || 'module scope'].join('\t'));
      }
      ts.forEachChild(node, walk);
    }
    walk(code);
  }
  const data = [];
  const routeKeys = new Set();
  const mountedClasses = new Set();
  for (const nest of app.get(ModulesContainer).values()) {
    for (const { metatype: cls } of nest.controllers.values()) {
      const matches = (classes.get(cls.name) || []).filter(
        (c) => c.paths.join('|') === [].concat(metaPath(cls)).join('|'),
      );
      assert.equal(matches.length, 1, cls.name + ' ' + metaPath(cls));
      const entry = matches[0];
      mountedClasses.add(entry);
      assert.ok(entry, 'missing source for ' + cls.name);
      for (const name of Object.getOwnPropertyNames(cls.prototype)) {
        if (name === 'constructor') continue;
        const handler = cls.prototype[name];
        const verb = RequestMethod[Reflect.getMetadata(METHOD_METADATA, handler)];
        if (!verb) continue;
        const meta = (key) => Reflect.getMetadata(key, handler) ?? Reflect.getMetadata(key, cls);
        const access =
          meta('public') || (meta('roles') ?? ['ADMIN', 'OPERATOR', 'VIEWER']).join(',');
        const declaredStatus = Reflect.getMetadata(HTTP_CODE_METADATA, handler);
        const method = entry.methods.get(name);
        assert.ok(method, cls.name + '.' + name);
        const signature = checker.getSignatureFromDeclaration(method);
        const response = checker
          .typeToString(checker.getReturnTypeOfSignature(signature), method)
          .replace(/\s+/g, ' ');
        const parameters = method.parameters.map(
          (p) => p.name.getText() + ':' + (p.type?.getText() || '?').replace(/\s+/g, ' '),
        );
        for (const prefix of [].concat(metaPath(cls)))
          for (const suffix of [].concat(metaPath(handler))) {
            const route = path.posix.join('/api/v1', prefix, suffix).replace(/\/$/, '');
            const ndjson = method.getText().includes('application/x-ndjson');
            const stream = ndjson
              ? 'NDJSON'
              : Reflect.getMetadata(SSE_METADATA, handler)
                ? 'SSE'
                : response.includes('StreamableFile')
                  ? 'download'
                  : 'JSON';
            const status = declaredStatus ?? (ndjson ? 200 : verb === 'POST' ? 201 : 200);
            data.push(
              [
                'route',
                verb,
                route,
                access === true ? 'public' : String(access),
                status,
                stream,
                entry.file + '#' + cls.name + '.' + name,
                parameters.join(',') || '-',
                response,
              ].join('\t'),
            );
            routeKeys.add(verb + ' ' + route);
          }
      }
    }
  }
  for (const [name, candidates] of classes) {
    for (const entry of candidates)
      if (!mountedClasses.has(entry))
        data.push(['unmounted-controller', name, entry.paths.join(','), entry.file].join('\t'));
  }
  const domainRows = fs
    .readFileSync(path.join(__dirname, 'write-owners.tsv'), 'utf8')
    .trim()
    .split('\n')
    .slice(1);
  const assigned = new Set();
  for (const row of domainRows) {
    for (const table of row.split('\t')[1].split(' ')) {
      assert.ok(!assigned.has(table), 'duplicate table owner: ' + table);
      assigned.add(table);
    }
  }
  assert.deepEqual(
    assigned,
    new Set([...writers.keys()].map((key) => key.split('\t')[0])),
    'table owners incomplete',
  );
  function metaPath(target) {
    return Reflect.getMetadata(PATH_METADATA, target) || '/';
  }
  const mounted = new Set(
    app
      .getHttpAdapter()
      .getInstance()
      .router.stack.filter((l) => l.route)
      .flatMap((l) =>
        Object.keys(l.route.methods).map(
          (v) => v.toUpperCase() + ' ' + l.route.path.replace(/\/$/, ''),
        ),
      ),
  );
  assert.deepEqual(routeKeys, mounted, 'Nest inventory differs from mounted Express router');
  const registry = app.get(TaskHandlerRegistry);
  for (const type of registry.handlers.keys()) {
    assert.ok(owners.has(type), 'missing task owner for ' + type);
    data.push(['handler', type, owners.get(type)].join('\t'));
  }
  assert.equal(typeof registry.graphPump, 'function');
  assert.equal(typeof registry.graphTriggerPump, 'function');
  for (const [key, methods] of writers)
    data.push(['table-write', key, [...methods].sort().join(',')].join('\t'));
  data.push(...book);
  return data.sort().join('\n') + '\n';
};
