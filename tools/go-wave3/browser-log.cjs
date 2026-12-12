const assert = require('node:assert/strict');
const http = require('node:http');
const { once } = require('node:events');
const { buffer } = require('node:stream/consumers');

async function browserLog(origin, cookie, path, prefix, tail) {
  const { chromium } = require(process.env.PLAYWRIGHT_MODULE);
  const logPath = '/api/v1' + path + '/logs';
  const streamPath = logPath + '/stream';
  const boundary = Buffer.byteLength(prefix);
  const offsets = [];
  const resumes = [];
  let disconnected = true;
  // Drop the selected HTTP page and truncate the SSE stream at the same log position.
  // Observe the retry header on the wire, after Chromium's network stack sets it.
  const proxy = http.createServer((request, response) => {
    const url = new URL(request.url, origin);
    if (url.pathname === logPath) {
      const offset = Number(url.searchParams.get('offset'));
      offsets.push(offset);
      if (disconnected && offset === boundary) return response.destroy();
    }
    const relay = http.request(origin, {
      path: request.url,
      method: request.method,
      headers: request.headers,
    });
    relay.on('error', (error) => response.destroy(error));
    relay.on('response', async (upstream) => {
      if (request.url === streamPath) {
        resumes.push(request.headers['last-event-id'] ?? null);
        if (resumes.length === 1) {
          const bytes = await buffer(upstream);
          const endOfFirst = bytes.indexOf('\n\n');
          const cut = bytes.indexOf(Buffer.from('中文 [REDACTED]'), endOfFirst + 2);
          if (endOfFirst < 1 || cut <= endOfFirst) {
            response.writeHead(502).end('Missing log boundary in SSE fixture');
            return;
          }
          response.writeHead(upstream.statusCode, { 'content-type': 'text/event-stream' });
          response.end(bytes.subarray(0, cut + 1));
          return;
        }
      }
      response.writeHead(upstream.statusCode, upstream.headers);
      upstream.pipe(response);
    });
    request.pipe(relay);
  });
  const browser = await chromium.launch(
    process.env.BROWSER_EXECUTABLE_PATH
      ? { executablePath: process.env.BROWSER_EXECUTABLE_PATH }
      : { channel: 'chrome' },
  );
  try {
    proxy.listen(0, '127.0.0.1');
    await once(proxy, 'listening');
    const entry = 'http://127.0.0.1:' + proxy.address().port;
    const ctx = await browser.newContext();
    const [name, value] = cookie.split('=');
    await ctx.addCookies([{ name, value, url: entry }]);
    const page = await ctx.newPage();

    // The task detail uses normal paged HTTP requests. Keep the good page on screen through
    // a lost request, then resume from that page's byte offset using the normal refresh button.
    await page.goto(entry + '/#' + path);
    const logText = (text) =>
      document.querySelector('pre[aria-label="执行日志"]')?.textContent === text;
    await page.waitForFunction(logText, prefix);
    assert.ok(offsets.includes(boundary));
    disconnected = false;
    const beforeRetry = offsets.length;
    await page.locator('.logs-panel').getByRole('button', { name: '刷新数据' }).click();
    await page.waitForFunction(logText, prefix + tail);
    assert.equal(offsets[beforeRetry], boundary);

    // Cut a real Go SSE response inside the first Chinese character of the second event.
    // Chromium must discard the partial event and send Last-Event-ID on its automatic retry.
    const events = await page.evaluate((url) => {
      return new Promise((resolve, reject) => {
        const feed = new EventSource(url);
        const received = [];
        const timeout = setTimeout(() => {
          feed.close();
          reject(Error('Chromium did not reconnect to the task log'));
        }, 15000);
        feed.addEventListener('log', (event) => {
          const data = JSON.parse(event.data);
          received.push({ id: event.lastEventId, ...data });
          if (data.complete) {
            feed.close();
            clearTimeout(timeout);
            resolve(received);
          }
        });
      });
    }, streamPath);
    const last = boundary + Buffer.byteLength(tail);
    assert.deepEqual(resumes, [null, String(boundary)]);
    assert.deepEqual(
      events.map((event) => event.nextOffset),
      [boundary, last, last],
    );
    assert.deepEqual(
      events.map((event) => Number(event.id)),
      [boundary, last, last],
    );
    assert.ok(events[0].content === prefix && events[1].content === tail);
    assert.equal(events[2].content, '');
  } finally {
    await browser.close();
    await new Promise((resolve) => proxy.close(resolve));
  }
}
module.exports = { browserLog };
