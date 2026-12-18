// Run with Playwright and Chromium to exercise actual layout and lazy loading.
const { chromium } = require("playwright");
const { readFileSync } = require("node:fs");
const assert = require("node:assert/strict");
const asset = name => readFileSync(__dirname + "/../internal/catalog/web/" + name, "utf8");

async function test() {
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
  try {
    const page = await browser.newPage();
    await page.route("http://localhost/**", route => {
      const path = new URL(route.request().url()).pathname;
      const files = {"/":"index.html", "/app.js":"app.js", "/picker.js":"picker.js", "/style.css":"style.css"};
      if (files[path]) return route.fulfill({
        contentType: path === "/" ? "text/html" : path.endsWith("css") ? "text/css" : "text/javascript",
        body: asset(files[path]),
      });
      if (path.startsWith("/api/media/")) return route.fulfill({
        contentType: "image/svg+xml",
        body: '<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180"><rect width="320" height="180" fill="red"/></svg>',
      });
      if (path === "/api/review") {
        const { action, id } = route.request().postDataJSON();
        assert.equal(action, "trash");
        items.splice(items.findIndex(item => item.id === id), 1);
      }
      const query = new URL(route.request().url()).searchParams;
      const offset = Number(query.get("offset"));
      const limit = Number(query.get("limit"));
      const replies = {
        "/api/status": { job: {}, library: "test" },
        "/api/sources": { sources: [], active: "" },
        "/api/items": {
          items: items.slice(offset, offset + limit), total: items.length, matched: items.length,
          offset, limit, tags: [], categories: [],
        },
      };
      return route.fulfill({ json: replies[path] || {} });
    });
    const items = Array.from({ length: 100 }, (_, i) => ({
      id: String(i), name: i + ".jpg", title: "Photo " + i, date: "2024-01-01",
    }));
    await page.goto("http://localhost/");
    page.setDefaultTimeout(4000);
    for (const last of [false, true]) {
      if (last) {
        await page.click("#last-top");
        await page.waitForSelector("#last-top:disabled");
      }
      const card = page.locator(".media-name").nth(20);
      await card.evaluate(el => el.scrollIntoView({ block: "center" }));
      const position = () => page.evaluate(() => document.querySelector("#cards").scrollTop);
      const before = await position();
      assert(before > 0);
      const title = await card.textContent();
      await card.click();
      await page.click("#editor-actions .media-actions > button");
      await page.getByRole("button", { name: "Move to Trash", exact: true }).click();
      await page.getByText(title, { exact: true }).waitFor({ state: "detached" });
      assert.equal(await position(), before, last ? "last page" : "first page");
    }
  } finally {
    await browser.close();
  }
}
test().catch(error => { console.error(error); process.exitCode = 1; });
