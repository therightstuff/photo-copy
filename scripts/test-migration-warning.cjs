"use strict";
const assert = require("node:assert/strict");
const { chromium } = require("playwright");

async function test() {
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
  try {
    const page = await browser.newPage();
    await page.addInitScript(() => document.addEventListener("DOMContentLoaded", () => {
      const banner = document.createElement("div");
      banner.textContent = "Automated migration test";
      banner.style.cssText = "position:fixed;inset:0 0 auto;background:gold;color:black;pointer-events:none;z-index:9999";
      document.body.append(banner);
    }));
    page.setDefaultTimeout(5000);
    const job = { id: "migration", kind: "Migrate selection", running: true, total: 3, done: 1,
      migrationWarning: { id: "first", reason: "sso" } };
    const actions = [];
    await page.route("http://localhost/**", async route => {
      const { pathname } = new URL(route.request().url());
      if (!pathname.startsWith("/api/")) {
        const file = pathname === "/" ? "/index.html" : pathname;
        return route.fulfill({ path: __dirname + "/../internal/catalog/web" + file });
      }
      if (pathname === "/api/migrations/control") {
        actions.push(route.request().postDataJSON());
        if (actions.length === 1) job.migrationWarning = { id: "second", reason: "connection" };
        else Object.assign(job, { migrationWarning: null, running: false, interruption: "stop" });
      }
      const data = {
        "/api/status": { job, library: "test", workspaceId: "test" },
        "/api/sources": { sources: [], active: "" },
        "/api/items": { items: [], albums: [], tags: [], categories: [], offset: 0, limit: 40, matched: 0, total: 0 },
      };
      return route.fulfill({ json: data[pathname] || {} });
    });
    await page.goto("http://localhost/");
    const dialog = page.getByRole("alertdialog", { name: "Migration paused" });
    await dialog.waitFor();
    await page.reload();
    await dialog.waitFor();
    assert.match(await dialog.innerText(), /SSO session has expired/);
    assert.equal(await dialog.locator("code").innerText(), "aws sso login");
    await page.keyboard.press("Escape");
    await dialog.waitFor({ state: "hidden" });
    await page.click("#review-warning");
    await dialog.getByRole("button", { name: "Retry and continue" }).click();
    await dialog.getByText(/could not reach AWS/).waitFor();
    assert.equal(await dialog.locator("code").isVisible(), false);
    const stop = dialog.getByRole("button", { name: "Stop" });
    page.once("dialog", confirm => confirm.dismiss());
    await stop.click();
    page.once("dialog", confirm => confirm.accept());
    await stop.click();
    await dialog.waitFor({ state: "hidden" });
    assert.deepEqual(actions, [
      { job: job.id, warning: "first", action: "retry" },
      { job: job.id, warning: "second", action: "stop" },
    ]);
  } finally {
    await browser.close();
  }
}
test().catch(error => { console.error(error); process.exitCode = 1; });
