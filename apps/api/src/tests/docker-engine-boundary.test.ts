import { strict as assert } from 'node:assert';
import { readFile, readdir } from 'node:fs/promises';
import { resolve, sep } from 'node:path';
import test from 'node:test';
import ts from 'typescript';

const command =
  /\bdocker(?:-compose|\s+(?:ps|compose|image|container|inspect|logs|pull|push|tag|save|load|buildx?|run|exec|network|volume|system|stop|restart|rm|start|kill|cp|events|version|info)\b)|curl\b[^\n]*--unix-socket|\bdocker\.(?:from_env|APIClient)\s*\(/;
function inspectLiterals(file: string, text: string) {
  const tree = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  const errors: string[] = [];
  const visit = (n: ts.Node) => {
    if (
      ts.isStringLiteralLike(n) ||
      ts.isTemplateHead(n) ||
      ts.isTemplateMiddle(n) ||
      ts.isTemplateTail(n)
    ) {
      const value = n.text;
      // User-facing archive conversion hints. Keep exceptions tied to the exact message.
      const hint =
        file.endsWith('/docker-save-archive.ts') &&
        [
          '请使用 docker image save --platform 按单一目标平台重新导出',
          '归档缺少 manifest.json，请使用 docker image save 导出镜像',
        ].includes(value);
      // APT package names describe software installation. No Docker command is executed.
      const shell = value
        .replace(/\bdocker-compose-(?:v2|plugin)\b/g, 'apt-package')
        .replace(/docker-compose; do/g, (match) =>
          file.endsWith('/plan-templates.ts') ? 'apt-package; do' : match,
        );
      if (!hint && command.test(shell))
        errors.push(
          tree.getLineAndCharacterOfPosition(n.getStart()).line + 1 + ': ' + value.slice(0, 80),
        );
      if (value === 'docker' || value === 'docker-compose') {
        const p = n.parent;
        const call =
          ts.isCallExpression(p) &&
          p.arguments[0] === n &&
          /(?:run|spawn|exec|execute|execFile|remote)(?:Sync)?$/.test(p.expression.getText(tree));
        const args =
          ts.isArrayLiteralExpression(p) &&
          !(ts.isPropertyAssignment(p.parent) && p.parent.name.getText(tree) === 'enum') &&
          p.elements[0] === n &&
          p.elements[1] &&
          ts.isStringLiteralLike(p.elements[1]) &&
          command.test('docker ' + p.elements[1].text);
        const exported =
          file.endsWith('/service-logs/container-config.ts') &&
          args &&
          p.getText(tree).startsWith("['docker', 'run', '--name', c.name]");
        if (call || (args && !exported))
          errors.push(
            'Docker argv at ' + (tree.getLineAndCharacterOfPosition(n.getStart()).line + 1),
          );
      }
    }
    ts.forEachChild(n, visit);
  };
  visit(tree);
  return errors;
}
test('built-in Docker actions and browser fixtures cannot dispatch CLI commands', async () => {
  const src = resolve(__dirname, '../../src');
  const files = (await readdir(src, { recursive: true }))
    .filter((f) => f.endsWith('.ts') && !f.startsWith('tests' + sep))
    .map((f) => resolve(src, f));
  for (const name of ['monitor-event-browser', 'service-version-checks-browser'])
    files.push(resolve(src, '../../../tools/acceptance', name + '.cjs'));
  const violations: string[] = [];
  for (const file of files)
    violations.push(
      ...inspectLiterals(file.split(sep).join('/'), await readFile(file, 'utf8')).map(
        (hit) => file + ':' + hit,
      ),
    );
  assert.deepEqual(violations, []);
  for (const sample of [
    "ssh.execute(t, 'docker compose up')",
    "runner.run('docker',['build','.'])",
    "spawn(['docker','ps'])",
    "remote('curl --unix-socket /run/docker.sock http://localhost/info')",
  ])
    assert.ok(inspectLiterals('fixture.ts', sample).length);
});

test('application modules use resource operations instead of dispatching raw Engine requests', async () => {
  const root = resolve(__dirname, '../../src/modules');
  for (const file of await readdir(root, { recursive: true })) {
    if (!file.endsWith('.ts')) continue;
    const source = await readFile(resolve(root, file), 'utf8');
    assert.doesNotMatch(source, /\b(?:engine|docker|e)\s*\.\s*(?:json|stream)\s*[<(]/, file);
  }
});
