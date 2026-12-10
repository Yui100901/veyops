const assert = require('node:assert/strict');

// Close an EventSource after one real event, then reconnect from its byte ID.
async function browserLog(origin, cookie, path, offset, expected) {
  const { chromium } = require(process.env.PLAYWRIGHT_MODULE);
  const browser = await chromium.launch(
    process.env.BROWSER_EXECUTABLE_PATH
      ? { executablePath: process.env.BROWSER_EXECUTABLE_PATH }
      : { channel: 'chrome' },
  );
  try {
    const ctx = await browser.newContext();
    const [name, value] = cookie.split('=');
    await ctx.addCookies([{ name, value, url: origin }]);
    const page = await ctx.newPage();
    await page.goto(origin + '/api/v1/health');
    const events = await page.evaluate(
      async ({ path, offset }) => {
        const next = (cursor) =>
          new Promise((resolve, reject) => {
            const feed = new EventSource('/api/v1' + path + '/logs/stream?offset=' + cursor);
            const timer = setTimeout(() => {
              feed.close();
              reject(Error('SSE timeout'));
            }, 5000);
            feed.addEventListener('log', (e) => {
              clearTimeout(timer);
              feed.close();
              resolve({ id: e.lastEventId, ...JSON.parse(e.data) });
            });
            feed.onerror = () => {
              clearTimeout(timer);
              feed.close();
              reject(Error('SSE failed'));
            };
          });
        const first = await next(offset);
        return [first, await next(first.id)];
      },
      { path, offset },
    );
    assert.equal(events[0].content, expected);
    assert.equal(events[1].content, '');
    assert.equal(events[1].complete, true);
  } finally {
    await browser.close();
  }
}
module.exports = { browserLog };
