// PLAYWRIGHT_MODULE=... BROWSER_EXECUTABLE_PATH=... node tools/acceptance/graph-pan-browser.cjs
const assert = require('node:assert/strict');
const { browserFixture } = require('./web-fixture.cjs');

const fixture = `
  import { useState } from 'react';
  import { createRoot } from 'react-dom/client';
  import { NodeMap } from './pages/execution-graph/editor/ExecutionGraphCanvas';
  import './styles.css';
  import './pages/execution-graph/execution-graph.css';
  import './pages/execution-graph/editor/execution-graph-editor.css';
  const flow = {
    id: 'example', name: '测试',
    nodes: [
      { id: 'start', name: '开始', type: 'START', position: { x: 250, y: 200 } },
      { id: 'end', name: '结束', type: 'END', position: { x: 490, y: 200 } },
      { id: 'far', name: '远端', type: 'LOG', position: { x: 1800, y: 1200 } },
    ],
    edges: [{ from: 'start', to: 'end' }],
  };
  window.actions = [];
  function Example({ editable }) {
    const [multiple, setMultiple] = useState(false);
    const handlers = editable ? {
      onMove: (id, pos) => actions.push(['move', id, pos]),
      onSelect: id => actions.push(['select', id]),
      onEdgeSelect: i => actions.push(['edge', i]),
      onNodeDelete: () => {}, onNodeCopy: () => {},
      onConnectSource: id => actions.push(['port', id]),
      multiple, onMultipleChange: setMultiple, onBox: ids => actions.push(['box', ids]),
    } : {};
    return <NodeMap flow={flow} {...handlers} />;
  }
  createRoot(document.getElementById('root')).render(<><Example editable /><Example /></>);
`;

async function check(page) {
  await page.addStyleTag({
    content: '.graph-canvas {width: 700px; margin: 20px} .graph-canvas-scroll {max-height: 300px}',
  });
  for (const editable of [true, false]) {
    const canvas = page.locator('.graph-canvas').nth(editable ? 0 : 1);
    const viewport = canvas.locator('.graph-canvas-scroll');
    const offset = () => viewport.evaluate((v) => [v.scrollLeft, v.scrollTop]);
    const actions = () => page.evaluate(() => window.actions.splice(0));
    const { x, y } = await viewport.boundingBox();
    async function drag(x1, y1, x2, y2) {
      await page.mouse.move(x + x1, y + y1);
      await page.mouse.down();
      await page.mouse.move(x + x2, y + y2, { steps: 4 });
      await page.mouse.up();
    }
    for (const zoom of [100, 75, 50]) {
      const slider = canvas.getByRole('slider');
      await slider.press('End');
      for (let index = 0; index < (100 - zoom) / 5; index++) await slider.press('PageDown');
      assert.equal(await slider.inputValue(), String(zoom));
      await viewport.evaluate((v) => v.scrollTo(0, 0));
      await drag(660, 90, 580, 30);
      assert.deepEqual(await offset(), [80, 60]);
      await drag(600, 30, 630, 50);
      await drag(640, 30, 642, 31);
      assert.deepEqual(await offset(), [50, 40]);
      await drag(60, 50, -10, -5);
      await page.mouse.move(x + 400, y + 150);
      assert.deepEqual(await offset(), [120, 95]);
      for (const event of ['pointercancel', 'lostpointercapture']) {
        await page.mouse.move(x + 630, y + 30);
        await page.mouse.down();
        await page.mouse.move(x + 620, y + 20);
        await viewport.dispatchEvent(event, { pointerId: 1, pointerType: 'mouse' });
        const saved = await offset();
        await page.mouse.move(x + 580, y + 10);
        await page.mouse.up();
        assert.deepEqual(await offset(), saved);
        assert.equal(await viewport.getAttribute('data-panning'), null);
      }
      assert.deepEqual(await actions(), []);
      if (!editable) continue;
      const scale = zoom / 100;
      await viewport.evaluate((v) => v.scrollTo(50, 40));
      const node = canvas.locator('.graph-node').first();
      await node.click();
      await node.click({ button: 'right' });
      await page.getByRole('menu').waitFor();
      await page.keyboard.press('Escape');
      await canvas.locator('.graph-port-out').first().click();
      await page.mouse.click(x + 445 * scale - 50, y + 230 * scale - 40);
      assert.deepEqual(await actions(), [
        ['select', 'start'],
        ['select', 'start'],
        ['port', 'start'],
        ['edge', 0],
      ]);
      const sx = 300 * scale - 50,
        sy = 220 * scale - 40;
      await drag(sx, sy, sx + 24, sy + 12);
      assert.deepEqual(await actions(), [
        ['move', 'start', { x: 250 + 24 / scale, y: 200 + 12 / scale }],
      ]);
      await canvas.getByRole('button', { name: '多选' }).click();
      await drag(sx - 70 * scale, sy - 40 * scale, sx + 120 * scale, sy + 60 * scale);
      assert.deepEqual(await actions(), [['box', ['start']]]);
      assert.deepEqual(await offset(), [50, 40]);
      await canvas.getByRole('button', { name: /退出框选/ }).click();
    }
  }
}
browserFixture(fixture, check).then(() => console.log('Graph pan and selection passed.'));
