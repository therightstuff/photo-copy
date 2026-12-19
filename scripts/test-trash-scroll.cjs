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
      const files = {"/":"index.html", "/app.js":"app.js", "/clipboard.js":"clipboard.js", "/picker.js":"picker.js", "/style.css":"style.css"};
      if (files[path]) return route.fulfill({
        contentType: path === "/" ? "text/html" : path.endsWith("css") ? "text/css" : "text/javascript",
        body: asset(files[path]),
      });
      if (path.startsWith("/api/media/")) return route.fulfill({
        contentType: "image/svg+xml",
        body: `<svg xmlns="http://www.w3.org/2000/svg" width="320" height="${path.endsWith("/0") ? 60 : 600}"><rect width="320" height="600" fill="red"/></svg>`,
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
        "/api/status": { job: {}, library: "test", workspaceId: "test" },
        "/api/sources": { sources: [], active: "" },
        "/api/items": {
          items: items.slice(offset, offset + limit), total: items.length, matched: items.length,
          offset, limit, albums: [], tags: [], categories: [],
        },
      };
      return route.fulfill({ json: replies[path] || {} });
    });
    const items = Array.from({ length: 100 }, (_, i) => ({
      id: String(i), name: i + ".jpg", title: "Photo " + i, date: "2024-01-01",
    }));
    items[1].name = "Long filename ".repeat(15) + ".jpg";
    items[1].warnings = ["Missing date"];
    await page.goto("http://localhost/");
    page.setDefaultTimeout(4000);
    for (const size of [{ width: 1440, height: 1800 }, { width: 390, height: 700 }]) {
      await page.setViewportSize(size);
      await page.locator(".media-name").first().click();
      const layout = async () => {
        await page.locator("#preview img").evaluate(img => img.decode());
        return Promise.all(["#editor", "#edit-previous", "#edit-next"].map(
          selector => page.locator(selector).boundingBox(),
        ));
      };
      const initial = await layout();
      await page.click("#edit-next");
      assert.deepEqual(await layout(), initial);
      await page.locator("#editor").evaluate(el => { el.scrollTop = el.scrollHeight; });
      assert.deepEqual(await layout(), initial);
      await page.click("#edit-previous");
      assert.deepEqual(await layout(), initial);
      await page.click("#close-editor");
    }
    await page.setViewportSize({ width: 1280, height: 720 });
    await page.reload();
    const selectPage = page.locator("#select-page");
    await selectPage.check();
    assert(!await selectPage.evaluate(el => el === document.activeElement));
    await page.keyboard.press("ArrowRight");
    await page.waitForSelector("#previous-top:enabled");
    const secondPage = await page.inputValue("#start-top");
    assert.equal(secondPage, String(await page.locator(".card").count() + 1));
    await page.keyboard.press("ArrowLeft");
    await page.waitForSelector("#previous-top:disabled");
    assert(await selectPage.isChecked());
    await selectPage.uncheck();
    assert(!await selectPage.evaluate(el => el === document.activeElement));
    await page.keyboard.press("ArrowRight");
    await page.waitForSelector("#previous-top:enabled");
    await page.focus("#filters [name=q]");
    await page.keyboard.press("ArrowLeft");
    assert.equal(await page.inputValue("#start-top"), secondPage);
    await page.focus("#cards");
    await page.keyboard.press("ArrowLeft");
    await page.waitForSelector("#previous-top:disabled");

    async function checkFullscreenKeys(toggle) {
      await toggle.click();
      await page.waitForSelector(":fullscreen .fullscreen-arrow");
      const select = page.locator(":fullscreen #fullscreen-select");
      const box = await select.locator("..").boundingBox();
      assert(Math.abs(box.x + box.width / 2 - 640) < 1 && box.y + box.height >= 700);
      await page.keyboard.down("Space");
      await page.keyboard.down("Space");
      await page.keyboard.up("Space");
      assert(await select.isChecked(), "holding Space toggles only once");
      assert(await page.isChecked("#select-item-0"));
      await page.keyboard.press("ArrowRight");
      await page.waitForSelector(':fullscreen img[src="/api/media/1"]');
      assert(!await select.isChecked());
      await page.keyboard.press("ArrowLeft");
      await page.waitForSelector(':fullscreen img[src="/api/media/0"]');
      assert(await select.isChecked());
      await page.keyboard.press("Space");
      assert(!await select.isChecked());
      assert(!await page.isChecked("#select-item-0"));
      await page.click(":fullscreen .fullscreen-toggle");
      await page.waitForSelector(":fullscreen", { state: "detached" });
    }
    await checkFullscreenKeys(page.locator(".thumbnail .fullscreen-toggle").first());
    // Thumbnail fullscreen can advance beyond the cards on the underlying page.
    const thumbnails = page.locator(".thumbnail .fullscreen-toggle");
    const nextId = String(await thumbnails.count());
    await thumbnails.last().click();
    await page.waitForSelector(":fullscreen .fullscreen-arrow");
    await page.keyboard.press("ArrowRight");
    await page.waitForSelector(`:fullscreen img[src="/api/media/${nextId}"]`);
    await page.check("#fullscreen-select");
    assert.deepEqual(await page.evaluate(() => JSON.parse(sessionStorage.getItem("selection:test"))), [nextId]);
    assert.equal(await page.evaluate(() => sessionStorage.getItem("selection:test:offset")), nextId);
    assert.equal(await page.locator(".select-item:checked").count(), 0);
    await page.uncheck("#fullscreen-select");
    await page.click(":fullscreen .fullscreen-toggle");
    await page.waitForSelector(":fullscreen", { state: "detached" });
    await page.locator(".media-name").first().click();
    await page.keyboard.press("ArrowRight");
    assert.equal(await page.textContent("#edit-title"), items[1].name);
    for (const field of ["#media-title", "#media-description", "#category", "#tags"]) {
      await page.focus(field);
      await page.keyboard.press("ArrowLeft");
      assert.equal(await page.textContent("#edit-title"), items[1].name);
      await page.keyboard.press("ArrowRight");
      assert.equal(await page.textContent("#edit-title"), items[1].name);
      assert.equal(await page.evaluate(() => document.activeElement.id), field.slice(1));
    }
    await page.focus("#edit-previous");
    await page.keyboard.press("ArrowLeft");
    assert.equal(await page.textContent("#edit-title"), items[0].name);
    await checkFullscreenKeys(page.locator("#preview .fullscreen-toggle"));
    await page.fill("#media-title", "Draft");
    await page.focus("#edit-next");
    await page.keyboard.press("ArrowRight");
    await page.waitForSelector("#unsaved[open]");
    await page.keyboard.press("ArrowRight");
    await page.click("#keep-editing");
    assert.equal(await page.inputValue("#media-title"), "Draft");
    await page.click("#discard-editor");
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
      await page.click("#preview .media-controls .media-actions > button");
      await page.getByRole("button", { name: "Move to Trash", exact: true }).click();
      await page.getByText(title, { exact: true }).waitFor({ state: "detached" });
      assert.equal(await position(), before, last ? "last page" : "first page");
    }
  } finally {
    await browser.close();
  }
}
test().catch(error => { console.error(error); process.exitCode = 1; });
