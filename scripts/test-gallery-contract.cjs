// Offline reference model for the two writers. No AWS calls or media access.
"use strict";
const assert = require("node:assert/strict");
const { media, cases, control } = require("../internal/catalog/testdata/gallery.json");
const asset = n => structuredClone(media[n - 1]);

function utc(date) {
  // Date supplies whole seconds only. Keep the original fractional digits.
  const fraction = date.match(/\.(\d+)/)?.[1] ?? "";
  return new Date(date).toISOString().slice(0, 19) + "." + fraction.padEnd(9, "0") + "Z";
}

function matches(date, start, end) {
  const day = date.slice(0, 10);
  return utc(date) !== "0001-01-01T00:00:00.000000000Z" && start <= day && day <= end;
}

function facets(row, data) {
  const prefix = row.PK + (row.cloudTrashed ? "#TRASH" : "#ACTIVE");
  const key = utc(data.date) + "#" + data.id;
  const slot = (suffix, type, value) => ({
    PK: row.PK, SK: "FACET#" + data.id + "#" + suffix,
    browsePK: prefix + "#" + type + "#" + Buffer.from(value).toString("base64url"),
    browseSK: key
  });
  const rows = data.tags.map((tag, i) => slot("T" + String(i).padStart(2, "0"), "TAG", tag));
  if (data.category) rows.push(slot("C", "CATEGORY", data.category));
  return rows;
}

for (const c of cases.captureDays) {
  const row = asset(c.asset);
  const date = c.date ?? JSON.parse(row.data).date;
  assert.equal(matches(date, c.start, c.end), c.match);
  assert.equal(utc(date), c.utc ?? row.browseSK.split("#")[0]);
}
const tags = cases.replaceTags;
const tagged = asset(tags.asset);
const data = JSON.parse(tagged.data);
assert.deepEqual(facets(tagged, { ...data, tags: tags.after, category: "" }), tags.expectedSlots);

for (const c of cases.captureDays.filter(c => c.match)) {
  const row = asset(c.asset);
  const before = JSON.parse(row.data);
  if (c.date) before.date = c.date;
  row.data = JSON.stringify(before);
  const origin = row.dateOrigin;
  const db = library(row);
  db.commit(row.revision, "edited", "new title");
  assert.deepEqual(JSON.parse(row.data), { ...before, revision: "edited", title: "new title" });
  assert.equal(row.dateOrigin, origin);
}

for (const c of cases.absentDecoders) {
  const row = asset(c.asset);
  const code = row.kind === "video" ? "poster_tool_missing" : "heic_decoder_missing";
  // A missing tool affects pending work only. Never downgrade a verified preview.
  const pending = Object.fromEntries(Object.keys(row.thumbnails).map(width =>
    [width, { recipe: 1, status: "pending" }]));
  for (const rendition of Object.values(pending)) {
    if (rendition.status === "pending") Object.assign(rendition, { status: "error", retryable: true, code });
  }
  assert.deepEqual(pending, c.expected);
}

function library(row) {
  let sequence = BigInt(control.sequence);
  const receipts = new Map();
  const state = { row, writes: 0, slots: facets(row, JSON.parse(row.data)) };
  state.commit = (expected, revision, title, receipt) => {
    if (receipt && receipts.has(receipt)) return receipts.get(receipt);
    if (row.revision !== expected) return "conflict";
    const data = JSON.parse(row.data);
    if (title === undefined) row.cloudTrashed = false;
    else data.title = title;
    row.browsePK = row.PK + (row.cloudTrashed ? "#TRASH" : "#ACTIVE");
    data.revision = row.revision = revision;
    row.sequence = String(++sequence);
    row.data = JSON.stringify(data);
    const next = facets(row, data);
    state.writes += next.filter((slot, i) => slot.browsePK !== state.slots[i].browsePK).length;
    state.slots = next;
    const result = [revision, row.sequence];
    if (receipt) receipts.set(receipt, result);
    return result;
  };
  return state;
}

{
  const c = cases.staleRestore;
  const db = library(asset(c.asset));
  assert.deepEqual(db.commit(db.row.revision, c.producerTitleSave[0], "edit"), c.producerTitleSave);
  assert.equal(db.commit(c.expectedRevision, "stale"), c.result);
  assert.equal(db.row.cloudTrashed, c.cloudTrashed);
  assert.equal(db.writes, c.facetWrites);
  assert.equal(db.row.sequence, c.producerTitleSave[1]);
}
{
  const c = cases.restoreRace;
  const db = library(asset(c.asset));
  assert.deepEqual(db.commit(c.producerRead, c.restore[0]), c.restore);
  assert.equal(db.commit(c.producerRead, "stale", "edit"), c.producerAttempt);
  assert.deepEqual(db.commit(c.restore[0], c.rebasedTitleSave[0], "edit"), c.rebasedTitleSave);
  assert.equal(db.row.cloudTrashed, c.cloudTrashed);
  assert.equal(db.row.browsePK, c.expectedBrowsePK);
  assert(db.slots.every(slot => slot.browsePK.startsWith(c.expectedBrowsePK + "#")));
}
{
  const c = cases.batchReplay;
  const db = library(asset(c.asset));
  const initial = db.row.revision;
  const restore = () => db.commit(initial, c.restore[0], undefined, c.receiptSK);
  assert.deepEqual(restore(), c.restore);
  assert.deepEqual(db.commit(c.restore[0], c.producerTitleSave[0], "edit"), c.producerTitleSave);
  const before = db.writes;
  assert.deepEqual(restore(), c.replayResult);
  assert.equal(db.writes - before, c.facetWritesOnReplay);
  assert.deepEqual([db.row.revision, db.row.sequence], c.finalMedia);
  assert.equal(JSON.parse(db.row.data).title, "edit");
}

const start = performance.now();
let count = 0;
let matchesJan1 = 0;
for (let i = 0; i < 50000; i++) {
  const row = media[i % media.length];
  const data = JSON.parse(row.data);
  data.id = i.toString(16).padStart(64, "0");
  if (matches(data.date, "2026-01-01", "2026-01-01")) matchesJan1++;
  count += facets(row, data).length;
}
assert.equal(matchesJan1, 37500);
assert.equal(count, 100000);
console.log("Contract checks passed. 50,000 metadata rows and 100,000 facets in",
  (performance.now() - start).toFixed(1), "ms");
