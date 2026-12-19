// Run with the same jsdom setup as test-library-ui.cjs.
"use strict";
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { JSDOM } = require("jsdom");

const asset = (name) => readFileSync(join(__dirname, "../internal/catalog/web", name), "utf8");
const { window } = new JSDOM(asset("index.html"), { url: "http://localhost/", runScripts: "outside-only" });
const { document } = window;
window.IntersectionObserver = class {
  observe() {}
  disconnect() {}
};
window.HTMLDialogElement.prototype.showModal = function () { this.open = true; };
window.HTMLMediaElement.prototype.pause = function () { this.pausedByApp = true; };
window.HTMLElement.prototype.requestFullscreen = function () {
  document.fullscreenElement = this;
  this.onfullscreenchange();
};
document.exitFullscreen = () => {
  const frame = document.fullscreenElement;
  document.fullscreenElement = null;
  frame.onfullscreenchange();
};

async function test() {
  const items = ["photo.png", "clip.mp4"].map((name, i) => ({
    rotation: i ? 270 : 90, name, title: name, id: String(i), date: "2020-01-01", size: 500,
  }));
  window.fetch = async (url) => {
    if (!url.startsWith("/api/items?")) return new Promise(() => {});
    const limit = Number(new URL(url, window.location.href).searchParams.get("limit"));
    assert.equal(limit, 20);
    return { ok: true, json: async () => ({
      items, albums: [], offset: 0, total: 2, matched: 2, limit, tags: [], categories: [],
    }) };
  };
  window.sessionStorage.setItem("gallery:test", JSON.stringify({ filters: {}, fixedSize: 20 }));
  await window.eval(asset("clipboard.js") + "\n" + asset("app.js") + '\nrestoreView("test"); load();');
  assert.equal(document.querySelector("#page-size-top").value, "20");
  const editor = document.querySelector("#editor");
  const fullscreenCheck = () => document.querySelector("#fullscreen-select");
  function assertSelection(id, checked) {
    assert.equal(fullscreenCheck().value, id);
    assert.equal(fullscreenCheck().checked, checked);
    assert.equal(document.getElementById("select-item-" + id).checked, checked);
    if (editor.open) assert.equal(document.getElementById("edit-select").checked, checked);
  }
  const cards = document.querySelectorAll(".thumbnail");
  assert.equal(cards.length, items.length);
  assert(cards[0].querySelector("img"));
  const clip = cards[1].querySelector("video");
  assert(!cards[0].querySelector(".video-label"));
  for (const [duration, text] of [[NaN, "▶ Video"], [0.2, "0:01"], [75, "1:15"], [3723, "1:02:03"]]) {
    Object.defineProperty(clip, "duration", { value: duration, configurable: true });
    clip.dispatchEvent(new window.Event("loadedmetadata"));
    assert.equal(cards[1].querySelector(".video-label").textContent, text);
  }
  for (const card of cards) {
    for (const editing of [false, true]) {
      if (editing) card.querySelector(".open-preview").click();
      const frame = editing ? editor.querySelector(".media-frame") : card;
      assert.equal(frame.dataset.rotation, card === cards[0] ? "90" : "270");
      const container = frame.querySelector(".media-controls");
      assert(container.querySelector(".fullscreen-toggle"));
      assert.equal(container.querySelector(".media-actions > button").title,
        "Media actions · " + (card === cards[0] ? "photo.png" : "clip.mp4"));
      assert.deepEqual(Array.from(container.querySelectorAll(".media-menu button"), b => b.textContent),
        ["Rotate left", "Rotate right", "Move to Trash"]);
      const toggle = frame.querySelector(".fullscreen-toggle");
      const video = frame.querySelector("video");
      for (const escape of [false, true]) {
        toggle.click();
        assert.equal(document.fullscreenElement, frame);
        assert.equal(toggle.title, "Exit fullscreen");
        if (video) assert(video.controls);
        const id = video ? "1" : "0";
        assertSelection(id, escape);
        fullscreenCheck().focus();
        fullscreenCheck().click();
        assert.notEqual(document.activeElement, fullscreenCheck());
        assertSelection(id, !escape);
        if (escape) document.dispatchEvent(new window.KeyboardEvent("keydown", { key: "Escape" }));
        else toggle.click();
        assert.equal(document.fullscreenElement, null);
        assert.equal(toggle.title, "View fullscreen");
        assert.equal(fullscreenCheck(), null);
        assert.equal(editor.open, editing);
        if (video) {
          assert.equal(video.controls, editing);
          assert.equal(!!video.pausedByApp, !editing);
        }
      }
      if (card === cards[0]) {
        toggle.click();
        assert(frame.querySelector(".fullscreen-arrow").disabled);
        frame.querySelectorAll(".fullscreen-arrow")[1].click();
        assert.equal(document.fullscreenElement, frame);
        assert(frame.querySelector("video").controls);
        assertSelection("1", false);
        fullscreenCheck().click();
        assertSelection("1", true);
        assert.equal(document.getElementById("select-item-0").checked, false);
        if (editing) assert.equal(document.querySelector("#edit-title").textContent, "clip.mp4");
        assert(frame.querySelectorAll(".fullscreen-arrow")[1].disabled);
        frame.querySelector(".fullscreen-arrow").click();
        assert(frame.querySelector("img"));
        assertSelection("0", false);
        frame.querySelectorAll(".fullscreen-arrow")[1].click();
        assertSelection("1", true);
        fullscreenCheck().click();
        assertSelection("1", false);
        frame.querySelector(".fullscreen-toggle").click();
        assert.equal(document.fullscreenElement, null);
      }
      editor.open = false;
    }
  }
}
test().finally(() => window.close());
