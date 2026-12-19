// Run with the same jsdom setup as test-library-ui.cjs.
"use strict";
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { JSDOM } = require("jsdom");
const asset = (name) => readFileSync(join(__dirname, "../internal/catalog/web", name), "utf8");
const { window } = new JSDOM(asset("index.html"), {
  url: "http://localhost/", runScripts: "outside-only",
});
const $ = (id) => window.document.getElementById(id);
window.IntersectionObserver = class { disconnect() {} };
const catalogPage = {
  total: 81, albums: [], tags: [], categories: [], firstYear: 1998, lastYear: 2024,
  items: [{ id: "1", title: "Photo", date: "2020-01-01", size: 500 }],
};

async function afterRender(predicate, message) {
  await new Promise(setImmediate);
  assert(predicate(), message);
}

async function test() {
  let savedEdit;
  let review;
  let migration;
  let job;
  const ready = new Set();
  const migrated = new Set();
  const linked = new Set();
  const itemID = (index) => String(index).padStart(64, "0");
  window.fetch = async (input, options) => {
    const url = new URL(input, window.location.href);
    if (url.pathname === "/api/status" && job) {
      const migratingIds = migration.ids.filter(id => !migrated.has(id));
      return { ok: true, json: async () => ({ job: { ...job, migratingIds }, cloud: true }) };
    }
    if (url.pathname === "/api/sources") {
      return { ok: true, json: async () => ({ sources: [], active: "" }) };
    }
    if (url.pathname === "/api/selection") {
      const { ids } = JSON.parse(options.body);
      return { ok: true, json: async () => ids.map(id => ({ ...catalogPage.items[0], id })) };
    }
    if (url.pathname === "/api/migrate") {
      migration = JSON.parse(options.body);
      return { ok: true, json: async () => ({}) };
    }
    if (url.pathname === "/api/review") {
      review = JSON.parse(options.body);
      for (const id of review.ids) {
        if (review.action === "ready") ready.add(id);
        if (review.action === "mark-duplicates") linked.add(id);
        else linked.delete(id);
      }
      return { ok: true, json: async () => ({}) };
    }
    if (url.pathname === "/api/edit") {
      savedEdit = JSON.parse(options.body);
      return { ok: true, json: async () => ({}) };
    }
    if (url.pathname !== "/api/items") return new Promise(() => {});
    const status = url.searchParams.get("status");
    const indices = Array.from({ length: 81 }, (_, i) => i).filter(i =>
      (status !== "unreviewed" || !ready.has(itemID(i))) &&
      (status !== "pending" || !migrated.has(itemID(i))));
    const limit = Number(url.searchParams.get("limit"));
    const offset = Number(url.searchParams.get("offset") || 0);
    return {
      ok: true,
      json: async () => ({
        ...catalogPage,
        offset,
        limit,
        matched: indices.length,
        items: indices.slice(offset, offset + limit).map(index => ({
          ...catalogPage.items[0],
          id: itemID(index),
          manualDuplicates: linked.has(itemID(index))
            ? [...linked].filter(id => id !== itemID(index)) : undefined,
          name: `synthetic-${index}.png`,
        })),
      }),
    };
  };
  window.eval(asset("clipboard.js") + "\n" + asset("app.js") + "\nObject.assign(window, { restoreView, restoreSelection, load, pageSize, pollStatus: status });");
  window.restoreView("test");
  const selectionKey = "selection:workspace";
  window.sessionStorage.setItem(selectionKey, JSON.stringify([itemID(0), itemID(40)]));
  await window.restoreSelection("workspace");
  await window.load(40);
  assert.equal($("selected").textContent, "2 selected");
  assert($("cards").querySelector(".select-item").checked);
  $("select-page").click();
  $("select-page").click();
  assert.deepEqual(JSON.parse(window.sessionStorage.getItem(selectionKey)), [itemID(0)]);
  await window.load(0);
  assert($("cards").querySelector(".select-item").checked);
  $("clear-filters").click();
  assert.equal(window.sessionStorage.getItem(selectionKey), null);
  await afterRender(() => $("selected").textContent === "0 selected", "cleared selection");
  $("cards").querySelector(".select-item").click();
  await window.load(40);
  $("cards").querySelector(".select-item").click();
  $("ready-selection").click();
  await afterRender(() => $("selected").textContent === "0 selected", "ready clears both pages");
  assert.deepEqual(review, { ids: [itemID(0), itemID(40)], action: "ready" });
  assert.equal($("start").value, "41", "stay put when the items still match");
  assert.equal(window.sessionStorage.getItem(selectionKey), null);
  await window.load(0);
  const duplicates = $("mark-duplicates");
  for (const action of ["mark-duplicates", "unlink-duplicates"]) {
    const checks = $("cards").querySelectorAll(".select-item");
    checks[0].click();
    assert(duplicates.disabled);
    for (const index of [1, 2, 3]) checks[index].click();
    assert(!duplicates.disabled);
    assert.equal(duplicates.textContent, action === "mark-duplicates" ? "Mark as duplicates" : "Remove duplicate links");
    duplicates.click();
    await afterRender(() => duplicates.disabled, "four-item duplicate selection cleared");
    assert.deepEqual(review, { ids: [0, 1, 2, 3].map(itemID), action });
  }
  $("refresh").dataset.cloud = "yes";
  const migrationChecks = $("cards").querySelectorAll(".select-item");
  migrationChecks[0].click();
  migrationChecks[2].click();
  $("migrate").click();
  migrationChecks[1].click();
  await afterRender(() => $("selected").textContent === "1 selected", "migration clears only submitted items");
  assert.deepEqual(migration.ids, [itemID(0), itemID(2)]);
  assert(migrationChecks[0].disabled && migrationChecks[2].disabled, "lock the accepted batch before status arrives");
  assert(!migrationChecks[1].disabled);
  assert(!migrationChecks[0].checked && migrationChecks[1].checked);
  assert.deepEqual(JSON.parse(window.sessionStorage.getItem(selectionKey)), [itemID(1)]);
  migrationChecks[1].click();
  const filter = $("filters").elements.status;
  filter.value = "unreviewed";
  await window.load(12);
  $("cards").querySelector(".select-item").click();
  await window.load(35);
  $("cards").querySelector(".select-item").click();
  $("ready-selection").click();
  await afterRender(() => $("start").value === "13", "return to the first selection's exact offset");
  assert.equal($("page-top").textContent, "–52 of 77");
  assert.equal(window.sessionStorage.getItem(selectionKey + ":offset"), null);

  // Migration starts before the first item leaves the pending filter.
  filter.value = "pending";
  await window.load(8);
  $("select-page").click();
  await window.load(40);
  job = { id: "migration", kind: "Migrate selection", running: true, done: 0, total: 40 };
  $("migrate").click();
  await afterRender(() => $("selected").textContent === "0 selected", "migration accepted");
  assert.equal($("start").value, "41");
  assert.equal($("cards").querySelectorAll(".card.migrating").length, 8, "lock queued items from the preceding page");
  migrated.add(migration.ids[0]);
  await window.pollStatus();
  assert.equal($("start").value, "9", "return on the first removal during migration");
  await window.load(20);
  await window.pollStatus();
  assert.equal($("start").value, "21", "unchanged polls respect manual navigation");
  migrated.add(migration.ids[1]);
  await window.pollStatus();
  assert.equal($("start").value, "9", "each new removal can return to the selection start");
  for (const id of migration.ids.slice(2, 34)) migrated.add(id);
  await window.pollStatus();
  assertPagination("8–47 of 47", false, true);
  $("cards").scrollTop = 125;
  migrated.add(migration.ids[34]);
  await window.pollStatus();
  assertPagination("7–46 of 46", false, true);
  assert.equal($("cards").scrollTop, 125, "sliding the final page keeps the scroll position");
  job = { ...job, running: false };
  for (const id of migration.ids) migrated.add(id);
  await window.pollStatus();
  assertPagination("2–41 of 41", false, true);
  filter.value = "";
  await window.load(0);
  $("refresh").dataset.cloud = "";
  assert.equal($("filters").elements.after.min, "1998-01-01");
  assert.equal($("filters").elements.before.max, "2024-12-31");
  function assertPagination(label, previousDisabled, nextDisabled) {
    for (const suffix of ["", "-top"]) {
      assert.equal($("start" + suffix).value + $("page" + suffix).textContent, label);
      assert.equal($("previous" + suffix).disabled, previousDisabled);
      assert.equal($("next" + suffix).disabled, nextDisabled);
    }
  }
  assertPagination("1–40 of 81", true, false);
  assert(
    $("page-top").compareDocumentPosition($("cards")) & window.Node.DOCUMENT_POSITION_FOLLOWING,
  );
  assert(
    $("cards").compareDocumentPosition($("page")) & window.Node.DOCUMENT_POSITION_FOLLOWING,
  );
  for (const suffix of ["-top", ""]) {
    $("next" + suffix).click();
    await afterRender(() => $("start-top").value + $("page-top").textContent === "41–80 of 81", "next page");
    assertPagination("41–80 of 81", false, false);
    $("next" + suffix).click();
    await afterRender(() => $("start-top").value + $("page-top").textContent === "42–81 of 81", "last page");
    assertPagination("42–81 of 81", false, true);
    $("previous" + suffix).click();
    await afterRender(() => $("start-top").value + $("page-top").textContent === "41–80 of 81", "middle page");
    assertPagination("41–80 of 81", false, false);
    $("previous" + suffix).click();
    await afterRender(() => $("start-top").value + $("page-top").textContent === "1–40 of 81", "previous page");
    assertPagination("1–40 of 81", true, false);
  }
  for (const [suffix, size] of [["-top", 20], ["", 50], ["-top", 100], ["", 0]]) {
    const select = $("page-size" + suffix);
    select.value = String(size);
    select.dispatchEvent(new window.Event("change"));
    await afterRender(() => $("page-size").value === $("page-size-top").value, "sync page sizes");
    const count = Math.min(size || 40, 81);
    assertPagination("1–" + count + " of 81", true, count === 81);
    assert.equal($("cards").children.length, count);
    assert.equal(JSON.parse(window.sessionStorage.getItem("gallery:test")).fixedSize, size);
    if (size) assert.equal(window.pageSize(4), size);
  }
  $("last").click();
  await afterRender(() => $("start-top").value === "42", "last full page");
  $("first-top").click();
  await afterRender(() => $("start").value === "1", "first page");
  $("slider").value = "17";
  $("slider").dispatchEvent(new window.Event("input"));
  assert.equal($("start").value, "17");
  $("slider").dispatchEvent(new window.Event("change"));
  await afterRender(() => $("start-top").value === "17", "slider jump");
  $("start").value = "42";
  $("start").dispatchEvent(new window.Event("change"));
  assert.equal($("start").value, "17");
  $("start").value = "41";
  $("start").dispatchEvent(new window.Event("change"));
  await afterRender(() => $("start-top").value === "41", "typed jump");
  const library = "test";
  const key = "gallery:" + library;
  const saved = JSON.parse(window.sessionStorage.getItem(key));
  assert.equal(saved.offset, 40);
  saved.filters.q = "holiday";
  saved.sorts = [{ field: "title", direction: "asc" }];
  await window.load(0);
  window.sessionStorage.setItem(key, JSON.stringify(saved));
  window.restoreView(library);
  await window.load();
  assert.equal($("start").value, "41");
  assert.equal($("filters").elements.q.value, "holiday");
  assert.equal($("sorts").querySelector("select").value, "title");
  $("filters").elements.q.value = "";
  $("cards").style.setProperty("--columns", "3");
  assert.equal(window.pageSize(1), 39);
  assert.equal(window.pageSize(2), 156);
  assert.equal(window.pageSize(4), 636);
  $("cards").style.removeProperty("--columns");
  $("editor").showModal = () => { $("editor").open = true; };
  $("cards").querySelector(".media-name").click();
  const select = $("edit-select");
  assert(!select.checked);
  select.focus();
  assert.equal(window.document.activeElement, select);
  select.click();
  assert.notEqual(window.document.activeElement, select);
  assert($("cards").querySelector(".select-item").checked);
  assert.equal($("selected").textContent, "1 selected");
  assert(!$("labels").disabled);
  $("edit-previous").click();
  await afterRender(() => $("edit-title").textContent === "synthetic-39.png", "previous page");
  assert(!select.checked);
  $("edit-next").click();
  await afterRender(() => $("edit-title").textContent === "synthetic-40.png", "next page");
  assert(select.checked);
  $("media-title").value = "Draft";
  select.focus();
  assert.equal(window.document.activeElement, select);
  select.click();
  assert.notEqual(window.document.activeElement, select);
  assert(!$("cards").querySelector(".select-item").checked);
  assert.equal($("selected").textContent, "0 selected");
  assert($("labels").disabled);
  assert.equal($("media-title").value, "Draft");
  $("unsaved").showModal = () => { $("unsaved").open = true; };
  $("unsaved").close = () => { $("unsaved").open = false; };
  $("edit-next").click();
  assert($("unsaved").open);
  $("keep-editing").click();
  $("edit-next").click();
  assert.equal($("media-title").value, "Draft");
  $("discard-unsaved").click();
  assert.equal($("edit-title").textContent, "synthetic-41.png");
  assert.equal(savedEdit, undefined);
  $("media-title").value = "Updated";
  $("edit-previous").click();
  $("save-unsaved").click();
  await afterRender(() => $("edit-title").textContent === "synthetic-40.png", "save before moving");
  assert.equal(savedEdit.title, "Updated");
  assert.deepEqual(savedEdit.ids, [itemID(41)]);
  await window.load(0);
  $("cards").querySelector(".media-name").click();
  assert($("edit-previous").disabled);
  await window.load(41);
  $("cards").querySelectorAll(".media-name")[39].click();
  assert($("edit-next").disabled);
  const checks = $("cards").querySelectorAll(".select-item");
  checks[0].click();
  $("labels").click();
  assert(select.checked);
  checks[1].click();
  $("labels").click();
  assert(select.closest("[hidden]"), "bulk editor hides item selection");
}
test().finally(() => window.close());
