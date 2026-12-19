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
        body: '<svg xmlns="http://www.w3.org/2000/svg" width="320" height="180"><rect width="320" height="180" fill="red"/></svg>',
      });
      if (path === "/api/review") {
        const { action } = route.request().postDataJSON();
        rotation = (rotation + (action === "rotate-left" ? 270 : 90)) % 360;
      }
      const replies = {
        "/api/status": {job:{}, library:"test"},
        "/api/sources": {sources:[], active:""},
        "/api/items": {items:[{id:"1", name:filename, title:"Photo", rotation, date:"2024-01-01"}],
          total:1, matched:1, offset:0, limit:40, albums:[], tags:[], categories:[]},
      };
      return route.fulfill({json: replies[path] || {}});
    });
    let rotation = 0;
    let filename = "a.jpg";
    await page.goto("http://localhost/");
    page.setDefaultTimeout(4000);
    async function checkControls(frame, edge) {
      // Resizing can repaginate the grid. Measure all three boxes in one layout.
      const { box, actions, toggle, title, thumbnail } = await frame.evaluate(el => {
        const menu = el.querySelector(".media-actions > button");
        return {
          box: el.getBoundingClientRect().toJSON(),
          actions: menu.getBoundingClientRect().toJSON(),
          toggle: el.querySelector(".fullscreen-toggle").getBoundingClientRect().toJSON(),
          title: menu.title,
          thumbnail: el.classList.contains("thumbnail"),
        };
      });
      assert(actions.width >= 16 && toggle.width >= 16);
      if (thumbnail) {
        assert.equal(actions.right, toggle.right);
        assert(actions.top > toggle.bottom, JSON.stringify({box, actions, toggle}));
        assert(Math.abs(box.bottom - actions.bottom - edge) <= 1);
      } else {
        assert(actions.x >= box.x && actions.right < toggle.x);
        assert.equal(actions.y, toggle.y);
      }
      assert(Math.abs(toggle.y - box.y - edge) <= 1);
      assert(Math.abs(box.x + box.width - toggle.x - toggle.width - edge) <= 1);
      assert.equal(title, "Media actions · Photo");
    }
    for (const scale of [1, 2, 4]) {
      if (scale > 1) await page.click("#smaller");
      await page.waitForSelector(`.cards[data-scale="${scale}"] .thumbnail`);
      await page.locator(".thumbnail img").evaluate(async el => {
        await el.decode();
        window.originalPhoto = el;
      });
      await checkControls(page.locator(".thumbnail"), scale === 4 ? 2 : 6);
      for (const [direction, angle] of [["left",270],["right",0],["right",90],["left",0]]) {
        await page.click(".card .media-actions > button");
        await page.getByText("Rotate " + direction, {exact:true}).click();
        const frame = page.locator(`.thumbnail[data-rotation="${angle}"]`);
        await frame.scrollIntoViewIfNeeded();
        const img = frame.locator("img");
        assert(await img.evaluate(el => el === window.originalPhoto && el.naturalWidth > 0),
          "rotation must keep the decoded photo in the grid");
        const box = await frame.boundingBox();
        const media = await img.boundingBox();
        assert(box.height > 20 && media.height > 0);
        for (const edge of ["x","y","width","height"])
          assert(Math.abs(box[edge]-media[edge]) <= 3, JSON.stringify({scale,angle,box,media}));
      }
    }
    for (const width of [390, 561, 901, 1280]) {
      await page.setViewportSize({ width, height: 720 });
      await checkControls(page.locator(".thumbnail"), 2);
    }
    await page.click(".media-name");
    await page.locator("#preview img").evaluate(img => img.decode());
    await page.fill("#media-title", "Draft");
    for (const angle of [0, 90, 180, 270]) {
      const frame = page.locator(`#preview .media-frame[data-rotation="${angle}"]`);
      await frame.waitFor();
      await checkControls(frame, 6);
      const box = await frame.boundingBox();
      const ratio = angle % 180 ? 180 / 320 : 320 / 180;
      assert(Math.abs(box.width - box.height * ratio) < 1, JSON.stringify({ angle, box }));
      assert.equal(await page.inputValue("#media-title"), "Draft");
      await frame.locator(".media-actions > button").click();
      await page.getByRole("button", { name: "Rotate right", exact: true }).click();
    }
    await page.waitForSelector('#preview .media-frame[data-rotation="0"]');

    // Supply video metadata without depending on a browser codec or a media download.
    filename = "clip.mp4";
    await page.addInitScript(() => {
      window.IntersectionObserver = class { observe() {} disconnect() {} };
      sessionStorage.clear();
    });
    await page.reload();
    for (const scale of [1, 2, 4]) {
      if (scale > 1) await page.click("#smaller");
      const frame = page.locator(`.cards[data-scale="${scale}"] .thumbnail`);
      await frame.waitFor();
      const { box, label, menu } = await frame.evaluate(el => {
        const video = el.querySelector("video");
        Object.defineProperty(video, "duration", { value: 3723 });
        video.dispatchEvent(new Event("loadedmetadata"));
        return {
          box: el.getBoundingClientRect().toJSON(),
          label: el.querySelector(".video-label").getBoundingClientRect().toJSON(),
          menu: el.querySelector(".media-actions > button").getBoundingClientRect().toJSON(),
        };
      });
      assert.equal(await frame.locator(".video-label").innerText(), "1:02:03");
      assert(Math.abs(label.left + label.width / 2 - box.left - box.width / 2) < 1);
      assert(label.bottom <= box.bottom && label.bottom >= box.bottom - 8);
      assert(label.right < menu.left);
    }

    // Exercise the browser's native video keyboard handling with a local stream.
    const video = page.locator(".thumbnail video");
    await video.evaluate(async el => {
      const canvas = document.createElement("canvas");
      el.srcObject = canvas.captureStream();
      canvas.getContext("2d").fillRect(0, 0, 100, 100);
      await el.play();
    });
    await page.click(".thumbnail .fullscreen-toggle");
    const check = page.locator(":fullscreen #fullscreen-select");
    await check.waitFor();
    for (const selected of [true, false]) {
      await video.focus();
      await page.keyboard.press("Space");
      assert.equal(await check.isChecked(), selected);
      assert(await video.evaluate(el => el.controls && !el.paused));
    }
  } finally {
    await browser.close();
  }
}
test().catch(error => { console.error(error); process.exitCode = 1; });
