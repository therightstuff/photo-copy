// Run with Playwright and Chromium to check actual scroll and button positions.
"use strict";
const assert = require("node:assert/strict");
const { chromium } = require("playwright");

async function test() {
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
  try {
    const page = await browser.newPage({ viewport: { width: 1080, height: 820 } });
    const job = { id: "live", kind: "Test", running: true, total: 10, done: 0, pages: 0 };
    const saved = { id: "saved", kind: "Saved", batchCounts: "warnings=1 errors=0 successes=10 failures=0 skipped=0", started: "2026-01-01", pages: 12 };
    let filtered = 3;
    let revision = 0;
    let hold;
    await page.route("http://localhost/**", async route => {
      const { pathname, searchParams } = new URL(route.request().url());
      if (!pathname.startsWith("/api/")) {
        const file = pathname === "/" ? "/index.html" : pathname;
        return route.fulfill({ path: __dirname + "/../internal/catalog/web" + file });
      }
      if (pathname.startsWith("/api/activity/")) {
        const [, , , id, number] = pathname.split("/");
        const level = searchParams.get("level");
        const n = searchParams.get("tail") === "true" ? filtered : Number(number);
        const text = (n % 2 ? "line\n".repeat(100 + revision) : "") + id + "-" + n + "-" + revision;
        if (hold) await hold;
        return route.fulfill({ json: level ? { text, page: n, pages: filtered } : text });
      }
      const data = {
        "/api/status": { job, library: "test", workspaceId: "test" },
        "/api/activity": [saved],
        "/api/sources": { sources: [], active: "" },
        "/api/items": { items: [], albums: [], tags: [], categories: [], offset: 0, limit: 40, matched: 0, total: 0, migrated: 0, dirty: 0 },
      };
      return route.fulfill({ json: data[pathname] || {} });
    });
    await page.goto("http://localhost/");
    await page.selectOption("#poll", "0");
    const poll = () => page.evaluate(() => window.status());
    for (const width of [360, 720, 1080]) {
      await page.setViewportSize({ width, height: 820 });
      let previous;
      for (const name of ["a.jpg", "really-long-".repeat(24) + ".mov"]) {
        job.currentFile = name;
        job.batchCounts = "warnings=" + (previous ? 1024 : 0) + " errors=0 successes=0 failures=0 skipped=0";
        await poll();
        const summary = await page.locator("#job").boundingBox();
        const file = await page.locator("#job-file").boundingBox();
        const counts = await page.locator("#job-counts").boundingBox();
        assert(counts.y >= summary.y + summary.height);
        assert(file.y >= counts.y + counts.height);
        assert(file.x >= 0 && file.x + file.width <= width);
        if (previous) assert.deepEqual(summary, previous);
        previous = summary;
      }
    }
    await page.click("#job-details summary");
    const viewer = page.locator("#job-log");
    const log = viewer.locator("pre");
    const button = name => viewer.getByRole("button", { name, exact: true });
    const positions = container => container.locator(".log-pagination button").evaluateAll(
      buttons => buttons.map(b => [b.textContent, b.getBoundingClientRect().x, b.getBoundingClientRect().y]));
    const visible = async (number, bottom = true) => {
      await log.filter({ hasText: "live-" + number + "-" + revision }).waitFor();
      assert.equal(await log.evaluate(el => el.scrollTop + el.clientHeight >= el.scrollHeight - 1), bottom);
    };
    await log.filter({ hasText: "Waiting" }).waitFor();
    job.pages = 11;
    await poll();
    await visible(11);
    revision++;
    await poll();
    await visible(11);
    await button("Earlier").scrollIntoViewIfNeeded();
    const initial = await positions(viewer);
    let release;
    hold = new Promise(resolve => { release = resolve; });
    const requested = page.waitForRequest("http://localhost/api/activity/live/10");
    await button("Earlier").click();
    await requested;
    assert.deepEqual(await positions(viewer), initial);
    release();
    hold = null;
    await visible(10);
    assert.deepEqual(await positions(viewer), initial);
    await button("Earlier").click();
    await visible(9, false);
    assert.deepEqual(await positions(viewer), initial);
    await button("Later").click();
    await visible(10);
    await button("First").click();
    await visible(1, false);
    job.pages = 13;
    revision++;
    await poll();
    await visible(1, false);
    await button("Last").click();
    await visible(13);
    assert.deepEqual(await positions(viewer), initial);
    job.pages = 15;
    await poll();
    await visible(15);
    await log.evaluate(el => { el.scrollTop = 0; });
    await viewer.locator("button:enabled").filter({ hasText: "Last" }).waitFor();
    revision++;
    await button("Last").click();
    await visible(15);
    await viewer.locator("select").selectOption("warning");
    await visible(3);
    await button("First").click();
    await visible(1, false);
    await button("Last").click();
    await visible(3);
    filtered = 5;
    await poll();
    await visible(5);
    job.running = false;
    filtered = 7;
    await poll();
    await visible(7);
    await page.click("#activity-history");
    const history = page.locator("#history-list");
    assert.equal(await history.locator("summary .muted").textContent(), saved.batchCounts);
    await history.locator("summary").click();
    await history.locator("pre").filter({ hasText: "saved-12" }).waitFor();
    const savedPositions = await positions(history);
    for (const [name, number] of [["Earlier", 11], ["First", 1], ["Later", 2], ["Last", 12]]) {
      await history.getByRole("button", { name, exact: true }).click();
      await history.locator("pre").filter({ hasText: new RegExp("saved-" + number + "-") }).waitFor();
      assert.deepEqual(await positions(history), savedPositions);
    }
  } finally {
    await browser.close();
  }
}
test().catch(error => { console.error(error); process.exitCode = 1; });
