"use strict";
const $ = (id) => document.getElementById(id);
let page = { items: [], offset: 0, limit: 40, matched: 0 };
const selected = new Map();
let editing = [];
let editingSelection = false;
let lastFinishedJob = "";
let timer;
let busy = false;
let disconnecting = false;
let migratingIds = new Set();
let sourceSignature = "";
let loadSequence = 0;
let sorts = [{ field: "timestamp", direction: "desc" }];
let savedSources = { sources: [], active: "" };
async function api(path, body) {
  const options =
    body === undefined
      ? {}
      : {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(body),
        };
  const response = await fetch("/api/" + path, options);
  if (!response.ok) {
    const error = new Error(await response.text());
    error.status = response.status;
    throw error;
  }
  return response.json();
}
function message(text, error = false) {
  $("message").textContent = text;
  $("message").hidden = !text;
  $("message").classList.toggle("error", error);
}
async function action(fn) {
  try {
    await fn();
  } catch (error) {
    message(error.message, true);
  }
}
function node(tag, text, cls) {
  const el = document.createElement(tag);
  if (text !== undefined) el.textContent = text;
  if (cls) el.className = cls;
  return el;
}
function choices(id, values) {
  $(id).replaceChildren(
    ...values.map((v) => {
      const o = node("option");
      o.value = v;
      return o;
    }),
  );
}
const changeLabels = {
  "rotate-left": "Rotate left",
  "rotate-right": "Rotate right",
  ready: "Mark ready",
  unreviewed: "Mark unreviewed",
  trash: "Move to Trash",
  restore: "Restore from Trash",
  "mark-duplicates": "Mark as duplicates",
  "unlink-duplicates": "Remove duplicate link",
  "edit details": "Edit details",
  "resolve conflict": "Resolve conflict",
};
let replaying = false;
function updateHistoryButtons() {
  for (const direction of ["undo", "redo"]) {
    const button = $(direction);
    const change = page.changes?.[direction];
    button.disabled = busy || replaying || !change;
    const shortcut = direction === "undo" ? "Ctrl/⌘ Z" : "Ctrl/⌘ Shift Z";
    button.title = [changeLabels[change?.label], shortcut].filter(Boolean).join(" · ");
  }
}
async function replay(direction) {
  if ($(direction).disabled) return;
  const change = page.changes[direction];
  replaying = true;
  updateHistoryButtons();
  try {
    await api("changes", { action: direction, id: change.id });
    clearSelection();
    message("");
    $("change-feedback").textContent =
      (direction === "undo" ? "Undone · " : "Redone · ") + changeLabels[change.label];
  } catch (error) {
    $("change-feedback").textContent = error.message;
  }
  try {
    await load();
  } finally {
    replaying = false;
    updateHistoryButtons();
  }
}
for (const direction of ["undo", "redo"])
  $(direction).onclick = () => action(() => replay(direction));
document.addEventListener("keydown", (event) => {
  if (disconnecting) return;
  if (event.defaultPrevented || event.isComposing || event.altKey ||
      !(event.metaKey || event.ctrlKey) || event.key.toLowerCase() !== "z" ||
      document.querySelector("dialog[open]") || event.target.isContentEditable ||
      event.target.matches("textarea, input:not([type=checkbox])")) return;
  event.preventDefault();
  $(event.shiftKey ? "redo" : "undo").click();
});
let snapshot;
let selecting = false;

function selectionPayload(ids) {
  if (ids && (!snapshot || ids.length <= 640)) return { ids };
  const bits = new Uint8Array(Math.ceil(snapshot.rows.length / 8));
  const included = ids ? new Set(ids) : selected;
  snapshot.rows.forEach(({ id }, index) => {
    if (!included.has(id)) bits[index >> 3] |= 1 << (index % 8);
  });
  let bytes = "";
  for (const value of bits) bytes += String.fromCharCode(value);
  return { token: snapshot.token, excluded: btoa(bytes) };
}

function confirmChange(label, count) {
  if (!snapshot || count <= snapshot.undoLimit) return true;
  return window.confirm(label + " for " + count.toLocaleString() +
    " items? This action cannot be undone and will clear undo and redo history.");
}

function installSnapshot(data, excluded = "") {
  const bytes = atob(excluded);
  if (excluded && bytes.length !== Math.ceil(data.rows.length / 8))
    throw new Error("Selection changed. Select items again.");
  selected.clear();
  snapshot = { ...data, members: new Set(data.rows.map(row => row.id)) };
  data.rows.forEach((row, n) => {
    if (!(bytes.charCodeAt(n >> 3) & (1 << (n % 8))) && !migratingIds.has(row.id))
      selected.set(row.id, row);
  });
}

function syncSelection() {
  for (const item of page.items) {
    const input = $("select-item-" + item.id);
    if (input) input.checked = selected.has(item.id);
    if (selected.has(item.id)) selected.set(item.id, item);
  }
  saveSelection();
  selectionState();
}

$("clear-selection").onclick = () => {
  clearSelection();
  syncSelection();
};
$("select-all").onclick = () => action(async () => {
  const query = filterQuery().toString();
  const origin = page.offset;
  selecting = true;
  selectionState();
  try {
    const data = await api("selection/all?" + query, {});
    if (query !== filterQuery().toString() || busy) return;
    selectionOffset = origin;
    installSnapshot(data);
    syncSelection();
  } finally {
    selecting = false;
    selectionState();
  }
});

let selectionKey;
let restoringSelection;
let selectionOffset = 0;
let selectionReturn;

function selectItem(item, offset = page.offset) {
  if (snapshot && !snapshot.members.has(item.id)) {
    message("Clear the selection and select all again to include new matches.", true);
    return;
  }
  if (!selected.size) selectionOffset = offset;
  selected.set(item.id, item);
}
function selectionOrigin() {
  return { offset: selectionOffset, matched: page.matched, view: filterQuery().toString() };
}
function saveSelection() {
  if (!selected.size) snapshot = null;
  if (!selectionKey) return;
  try {
    if (selected.size) {
      const saved = snapshot && selected.size > 640 ? selectionPayload() : [...selected.keys()];
      sessionStorage.setItem(selectionKey, JSON.stringify(saved));
      sessionStorage.setItem(selectionKey + ":offset", String(selectionOffset));
    } else {
      sessionStorage.removeItem(selectionKey);
      sessionStorage.removeItem(selectionKey + ":offset");
    }
  } catch { /* Selection still works when browser storage is unavailable. */ }
}
function clearSelection() {
  selectionReturn = null;
  snapshot = null;
  selected.clear();
  saveSelection();
}
async function restoreSelection(workspace) {
  selectionKey = "selection:" + workspace;
  let ids;
  try {
    ids = JSON.parse(sessionStorage.getItem(selectionKey));
    const offset = Number(sessionStorage.getItem(selectionKey + ":offset") ?? page.offset);
    selectionOffset = Number.isSafeInteger(offset) && offset >= 0 ? offset : page.offset;
  } catch { return; }
  if (ids?.token && ids.excluded) {
    const sequence = loadSequence;
    try {
      const data = await api("selection/" + encodeURIComponent(ids.token));
      if (sequence === loadSequence) {
        installSnapshot(data, ids.excluded);
        saveSelection();
      }
    } catch (error) {
      clearSelection();
      message(error.message, true);
    }
    return;
  }
  if (!Array.isArray(ids) || !ids.length || ids.length > 640 ||
      !ids.every((id) => typeof id === "string" && /^[0-9a-f]{64}$/.test(id)) ||
      new Set(ids).size !== ids.length) return;
  const trashed = $("filters").elements.namedItem("status").value === "trash";
  const sequence = loadSequence;
  try {
    const items = await api("selection", { ids, trashed });
    if (sequence !== loadSequence) return;
    for (const item of items) if (!migratingIds.has(item.id)) selected.set(item.id, item);
    saveSelection();
  } catch (error) {
    message("Could not restore selection: " + error.message, true);
  }
}
function selectableItems() {
  return page.items.filter((item) => !migratingIds.has(item.id));
}
function setItemSelection(item, check, offset = page.offset) {
  if (migratingIds.has(item.id)) {
    check.checked = false;
    return;
  }
  if (check.checked && !snapshot && selected.size >= 640 && !selected.has(item.id)) {
    check.checked = false;
    const warning = "Use Select all matching items to select more than 640.";
    if (check === $("fullscreen-select")) $("fullscreen-selection-text").textContent = warning;
    else if (check === $("edit-select")) $("selection-error").textContent = warning;
    else message(warning, true);
    return;
  }
  if (check.checked) {
    selectItem(item, offset);
    check.checked = selected.has(item.id);
  } else selected.delete(item.id);
  const cardCheck = $("select-item-" + item.id);
  if (cardCheck) cardCheck.checked = check.checked;
  if (editor.open && editing.length === 1 && editing[0] === item.id) $("edit-select").checked = check.checked;
  saveSelection();
  selectionState();
}
function selectionState() {
  syncFullscreenSelection();
  updateHistoryButtons();
  const excluded = snapshot ? snapshot.rows.length - selected.size : 0;
  $("selected").textContent = selected.size.toLocaleString() + " selected" +
    (excluded ? " · " + excluded.toLocaleString() + " excluded" : "");
  $("clear-selection").hidden = !selected.size;
  $("select-all").hidden = !page.matched || (page.matched <= page.items.length && !snapshot) ||
    (!!snapshot && !excluded);
  $("select-all").disabled = busy || selecting;
  $("select-all").textContent = selecting ? "Selecting…" : "Select all " + page.matched.toLocaleString() + " matching items";
  const warning = $("undo-warning");
  warning.hidden = !snapshot || selected.size <= snapshot.undoLimit;
  if (!warning.hidden) warning.textContent = "Above " + snapshot.undoLimit.toLocaleString() +
    " items, edits, readiness and Trash changes cannot be undone and clear undo and redo history.";
  const selection = selected.size <= 640 ? [...selected.values()] : [];
  const restore = snapshot ? snapshot.trashed : selection.some((item) => item.trashed);
  $("trash-selection").textContent = restore ? "Restore selection" : "Trash selection";
  $("trash-selection").disabled = busy || !selected.size;
  let canReady = false;
  for (const item of selected.values()) {
    if (!item.ready) {
      canReady = true;
      break;
    }
  }
  $("ready-selection").disabled = busy || restore || !canReady;
  const duplicates = $("mark-duplicates");
  duplicates.title = selected.size > 640 ? "Select up to 640 items to link duplicates" : "";
  duplicates.disabled = busy || restore || selection.length < 2;
  const linked = selection.length >= 2 && selection.every((item) => {
    const peers = new Set(item.manualDuplicates);
    return selection.every((other) => item.id === other.id || peers.has(other.id));
  });
  duplicates.dataset.action = linked ? "unlink-duplicates" : "mark-duplicates";
  duplicates.textContent = linked && selection.length > 2
    ? "Remove duplicate links" : changeLabels[duplicates.dataset.action];
  $("labels").disabled = busy || !selected.size;
  updatePreviewEstimate();
  $("migrate").disabled = busy || !selected.size || !$("refresh").dataset.cloud || restore;
  const selectable = selectableItems();
  $("select-page").disabled = !selectable.length;
  $("select-page").checked = selectable.length > 0 && selectable.every((i) => selected.has(i.id));
}
let viewKey;
let scale = 1;
let fixedSize = 0;
function restoreView(library) {
  viewKey = "gallery:" + library;
  try {
    const view = JSON.parse(sessionStorage.getItem(viewKey));
    if (!view) return;
    if (view.filters.album) $("album-filter").add(new Option(view.filters.album));
    for (const field of $("filters").elements) {
      if (field.name) field.value = view.filters[field.name] ?? "";
    }
    if (Array.isArray(view.sorts) && view.sorts.length && view.sorts.every(
      (sort) => sortFields.some(([value]) => value === sort.field) &&
        ["asc", "desc"].includes(sort.direction),
    )) sorts = view.sorts;
    fixedSize = [20, 50, 100].includes(view.fixedSize) ? view.fixedSize : 0;
    if ([1, 2, 4].includes(view.scale)) scale = view.scale;
    if (Number.isSafeInteger(view.offset) && view.offset >= 0) page.offset = view.offset;
    renderSorts();
  } catch { /* Storage may be unavailable or contain an older format. */ }
}
function pageSize(zoom) {
  if (fixedSize) return fixedSize;
  const columns = (Number(getComputedStyle($("cards")).getPropertyValue("--columns")) || 1) * zoom;
  return Math.floor(40 * zoom * zoom / columns) * columns;
}
function showRange(suffix, start) {
  $("start" + suffix).value = start;
  $("page" + suffix).textContent = page.matched
    ? `–${Math.min(start + page.limit - 1, page.matched)} of ${page.matched}`
    : "0 results";
}
function filterQuery() {
  const query = new URLSearchParams(new FormData($("filters")));
  for (const sort of sorts) query.append("sort", sort.field + ":" + sort.direction);
  return query;
}
function itemsQuery(offset, limit) {
  const query = filterQuery();
  query.set("offset", offset);
  query.set("limit", limit);
  return query;
}
function galleryStatus(text) {
  for (const suffix of ["", "-top"]) $("page" + suffix).textContent = text;
}

$("stop-scan").onclick = () => {
  $("filters").elements.namedItem("status").value = "";
  refreshFilters();
};

// Give the initial guess the weight of one item. Only sample when the
// completed count advances, so polling a slow file doesn't count it twice.
function progressEstimate(initialSeconds) {
  let start, first, last, seconds;
  return (done, total) => {
    if (!total || done >= total) return "";
    if (start === undefined || done < last) {
      start = performance.now();
      first = done;
      seconds = initialSeconds;
    } else if (done > last) {
      const elapsed = (performance.now() - start) / 1000;
      seconds = (initialSeconds + elapsed) / (1 + done - first);
    }
    last = done;
    const remaining = Math.ceil(seconds * (total - done));
    if (remaining < 60) return "About " + remaining + "s left";
    const minutes = Math.round(remaining / 60);
    if (minutes < 60) return "About " + minutes + "m left";
    return "About " + Math.floor(minutes / 60) + "h " + minutes % 60 + "m left";
  };
}

async function scanDuplicates(query, signal) {
  const estimate = progressEstimate(0.1);
  const started = Date.now();
  const bar = $("scan-progress");
  bar.removeAttribute("value");
  let detail = "Reading the catalog before checking local photos and videos";
  let label = "Finding duplicates…";
  function render() {
    if (signal.aborted) return;
    $("duplicate-scan").hidden = false;
    $("scan-label").textContent = label + " · " + Math.floor((Date.now() - started) / 1000) + " s elapsed";
    $("scan-detail").textContent = detail;
    galleryStatus(bar.hasAttribute("value") ? "Checking " + bar.value + " / " + bar.max : label);
  }
  // Avoid flashing the banner on cached page changes.
  const reveal = setTimeout(render, 200);
  const clock = setInterval(render, 1000);
  try {
    query.set("progress", "1");
    const response = await fetch("/api/items?" + query, { signal });
    if (!response.ok) throw new Error(await response.text());
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    let buffer = "";
    while (true) {
      const { value, done } = await reader.read();
      buffer += decoder.decode(value, { stream: !done });
      const lines = buffer.split("\n");
      buffer = lines.pop();
      for (const line of lines) {
        const record = JSON.parse(line);
        if (record.error) throw new Error(record.error);
        if (!record.progress) return record;
        const { checked, total, cached, groups, skipped, file } = record.progress;
        bar.max = Math.max(1, total);
        bar.value = checked;
        label = `Checked ${checked} of ${total} · ${cached} cached · ${groups} duplicate groups · ${skipped} skipped`;
        detail = file ? "Checking content of " + file : checked < total ? "Grouping cached matches" : "Sorting matching media";
        const eta = estimate(checked, total);
        if (eta) label += " · " + eta;
        if (!$("duplicate-scan").hidden) render();
      }
      if (done) throw new Error("Duplicate scan ended before results arrived. Please retry.");
    }
  } finally {
    clearTimeout(reveal);
    clearInterval(clock);
  }
}

let loadingPage = false;
let duplicateScan;
async function load(offset = page.offset, zoom = scale, anchor = null, live = false,
  preserveScroll = offset === page.offset) {
  if (live && (loadingPage || document.fullscreenElement)) return;
  const limit = pageSize(zoom);
  const query = itemsQuery(offset, limit);
  const sequence = ++loadSequence;
  loadingPage = true;
  duplicateScan?.abort();
  duplicateScan = query.get("status") === "duplicates" ? new AbortController() : null;
  $("duplicate-scan").hidden = true;
  if (!live || !page.items.length) galleryStatus(duplicateScan ? "Finding duplicates…" : "Reading catalog…");
  let result;
  try {
    result = duplicateScan
      ? await scanDuplicates(query, duplicateScan.signal)
      : await api("items?" + query);
  } catch (error) {
    if (sequence !== loadSequence) return;
    galleryStatus("Could not load media");
    throw error;
  } finally {
    if (sequence === loadSequence) {
      loadingPage = false;
      duplicateScan = null;
      $("duplicate-scan").hidden = true;
    }
  }
  if (sequence !== loadSequence) return;
  const album = $("album-filter");
  const currentAlbum = album.value
    ? result.albums.find((name) => name.toLowerCase() === album.value.toLowerCase())
    : "";
  if (currentAlbum === undefined) {
    // The last matching card may have just been reviewed or trashed.
    album.value = "";
    clearSelection();
    return load(0, zoom);
  }
  if (result.cleanImport && !page.cleanImport) clearSelection();
  const lastOffset = Math.max(0, result.matched - result.limit);
  let targetOffset = Math.min(offset, lastOffset);
  // Compare successive results so each migration removal can move the
  // gallery back, while unchanged polls leave manual navigation alone.
  if (selectionReturn) {
    const origin = selectionReturn;
    const sameView = origin.view === filterQuery().toString();
    const removed = sameView && result.matched < origin.matched;
    origin.matched = result.matched;
    if (!sameView || !busy) selectionReturn = null;
    if (removed) targetOffset = Math.min(origin.offset, lastOffset);
  }
  if (targetOffset !== offset) {
    // Keep the scroll position when the last page slides back one item at a time.
    const sliding = offset > lastOffset && targetOffset === lastOffset;
    return load(targetOffset, zoom, anchor, false, sliding && preserveScroll);
  }
  // Leave playing videos and focused controls alone between changes.
  if (live && JSON.stringify(page) === JSON.stringify(result)) {
    for (const suffix of ["", "-top"]) showRange(suffix, offset + 1);
    for (const control of $("cards").querySelectorAll(".review input")) control.disabled = busy;
    return;
  }
  const scrollTop = preserveScroll ? $("cards").scrollTop : 0;
  if (!replaying) $("change-feedback").textContent = "";
  // A rotation changes only catalog metadata. Keep decoded photos on the
  // page even when their local drive or cloud connection is unavailable.
  const photos = new Map();
  for (const [index, item] of page.items.entries()) {
    const frame = $("cards").children[index]?.querySelector(".thumbnail");
    if (frame?.querySelector("img")?.naturalWidth) photos.set(item.id, { frame, title: item.title });
  }
  function cardThumbnail(item) {
    const photo = photos.get(item.id);
    if (!photo || photo.title !== item.title) return thumbnail(item);
    photo.frame.dataset.rotation = item.rotation || 0;
    return photo.frame;
  }
  page = result;
  if (editor.open) updateEditNavigation();
  videoObserver.disconnect();
  scale = zoom;
  $("cards").dataset.scale = scale;
  try {
    const filters = Object.fromEntries(new FormData($("filters")));
    sessionStorage.setItem(viewKey, JSON.stringify({ filters, sorts, scale, fixedSize, offset }));
  } catch { /* Browsing still works when session storage is blocked. */ }
  for (const name of ["after", "before"]) {
    const field = $("filters").elements.namedItem(name);
    field.min = page.firstYear ? String(page.firstYear).padStart(4, "0") + "-01-01" : "";
    field.max = page.lastYear ? String(page.lastYear).padStart(4, "0") + "-12-31" : "";
  }
  for (const item of page.items)
    if (selected.has(item.id)) selected.set(item.id, item);
  for (const id of ["total", "migrated", "dirty"]) $(id).textContent = page[id];
  $("pending").textContent = page.total - page.migrated;
  const workspaceTotal = page.workspaceTotal ?? page.total;
  for (const label of document.querySelectorAll(".workspace-total")) {
    label.textContent = "(" + workspaceTotal.toLocaleString() + " total)";
    label.title = "Unique photos and videos across all sources, including Trash";
  }
  album.replaceChildren(new Option("All albums", ""), ...page.albums.map((name) => new Option(name)));
  album.value = currentAlbum;
  choices("known-tags", page.tags);
  choices("known-categories", page.categories);
  const cards = page.items.map((item) => {
    const card = node("article", undefined, "card");
    const top = node("div", undefined, "card-top");
    const label = node("label", undefined, "check");
    const check = node("input", undefined, "select-item");
    check.type = "checkbox";
    check.checked = selected.has(item.id);
    check.setAttribute("aria-label", "Select " + item.title);
    check.id = "select-item-" + item.id;
    check.addEventListener("change", () => setItemSelection(item, check));
    label.append(
      check,
      node(
        "span",
        item.trashed ? "Trash" : item.migrated ? "Migrated" : item.ready ? "Ready" : "Unreviewed",
        item.migrated ? "badge migrated" : "badge",
      ),
    );
    if ([item.title, item.name, ...(item.paths || [])].some((value) => /(^|[^a-z0-9])unset($|[^a-z0-9])/i.test(value))) {
      label.append(node("span", "UNSET", "badge unset"));
    }
    top.append(label);
    if (item.dirty && item.migrated) top.append(node("span", "Changes pending", "muted"));
    const review = node("div", undefined, "card-top review");
    if (!item.trashed && !item.migrated) {
      const readyLabel = node("label", undefined, "check");
      const ready = node("input");
      ready.type = "checkbox";
      ready.checked = item.ready;
      ready.disabled = busy;
      ready.onchange = () => changeReview(ready, ready.checked ? "ready" : "unreviewed");
      ready.setAttribute("aria-label", "Ready for migration");
      readyLabel.title = "Ready for migration";
      readyLabel.append(ready, scale === 1 ? "Ready for migration" : "Ready");
      review.append(readyLabel);
    }
    const frame = scale > 1 || /\.(jpe?g|png|tiff?|gif|heic|webp)$/i.test(item.name) || isVideo(item)
      ? cardThumbnail(item) : null;
    const actions = mediaActions(item, changeReview);
    if (frame) {
      // A reused photo frame needs the current item's actions and Trash state.
      frame.querySelector(".media-actions")?.remove();
      frame.querySelector(".media-controls").prepend(actions);
    } else review.append(actions);
    function changeReview(control, operation) {
      control.disabled = true;
      action(async () => {
        try {
          await api("review", { id: item.id, action: operation });
          if ((operation === "trash" || operation === "restore") && selected.delete(item.id)) saveSelection();
          if (operation === "ready" || operation === "unreviewed") {
            if (selected.has(item.id)) selected.set(item.id, {
              ...item, ready: operation === "ready", approvalRevoked: operation === "unreviewed",
            });
            message(item.title + (operation === "ready" ? " is ready for migration." : " is no longer ready for migration."));
          } else message("");
        } finally {
          control.disabled = false;
          await load();
        }
      });
    }
    const name = node("button", item.title, "media-name");
    name.addEventListener("click", () => edit([item.id]));
    if (scale > 1) {
      name.title = item.title;
      card.append(top, frame, name, review);
      return card;
    }
    card.append(
      top,
      ...(frame ? [frame] : []),
      name,
      node(
        "p",
        item.date.slice(0, 10) +
          " · " +
          (item.size / 1048576).toFixed(1) +
          " MB",
        "muted",
      ),
    );
    card.append(
      node(
        "p",
        item.paths?.length ? item.paths.join(" · ") : "Cloud only",
        "path",
      ),
    );
    const chips = node("div", undefined, "chips");
    const hash = page.duplicateHashes?.[item.id];
    if (hash) {
      const manual = hash.startsWith("manual:");
      const group = node("span", (manual ? "Linked " : "Group ") + hash.split(":").pop().slice(0, 10), "badge");
      group.title = manual ? "Group includes manually linked duplicates" : "Media SHA-256 " + hash;
      chips.append(group);
    }
    for (const source of savedSources.sources) {
      if (
        item.paths?.some((path) =>
          path.replaceAll("\\", "/").startsWith("sources/" + source.id + "/"),
        )
      )
        chips.append(node("span", source.name, "chip"));
    }
    for (const t of [item.category, ...(item.tags || [])].filter(Boolean))
      chips.append(node("span", t, "chip"));
    card.append(chips, review);
    if (item.warnings?.length)
      card.append(node("p", "Import warnings · " + item.warnings.length, "warning"));
    if (item.error) card.append(node("p", item.error, "error"));
    return card;
  });
  $("cards").replaceChildren(...cards);
  for (const { id } of page.items) if (migratingIds.has(id)) updateMigratingCard(id, true);
  const target = anchor && cards[page.items.findIndex((item) => item.id === anchor)];
  $("cards").scrollTop = target ? target.offsetTop - cards[0].offsetTop : scrollTop;
  if (!cards.length)
    $("cards").append(
      node(
        "p",
        workspaceTotal
          ? "No media matches these filters. Clear filters to see all sources or select Trash to view trashed items."
          : page.cleanImport
            ? "Clean import in progress. Media will appear as files are extracted."
            : "Your library is empty. Import Takeout ZIPs to get started.",
      ),
    );
  for (const suffix of ["", "-top"]) {
    const start = $("start" + suffix);
    start.setCustomValidity("");
    start.hidden = !page.matched;
    start.disabled = !lastOffset;
    start.style.setProperty("--digits", Math.max(2, String(page.matched).length));
    const slider = $("slider" + suffix);
    slider.max = lastOffset + 1;
    slider.value = offset + 1;
    slider.disabled = !lastOffset;
    showRange(suffix, offset + 1);
    $("page-size" + suffix).value = String(fixedSize);
    $("first" + suffix).disabled = !offset;
    $("last" + suffix).disabled = offset === lastOffset;
    $("smaller" + suffix).disabled = scale === 4;
    $("larger" + suffix).disabled = scale === 1;
    $("previous" + suffix).disabled = !page.offset;
    $("next" + suffix).disabled = page.offset + page.limit >= page.matched;
  }
  selectionState();
}
function isVideo(item) {
  return /\.(mp4|mov|avi|mkv)$/i.test(item.name);
}
const videoObserver = new IntersectionObserver((entries) => {
  for (const { target, isIntersecting } of entries) {
    if (!target.isConnected) continue;
    if (isIntersecting) target.src = target.dataset.src;
    else if (target.hasAttribute("src")) {
      target.removeAttribute("src");
      target.load();
    }
  }
}, { rootMargin: "150px" });

function videoDuration(seconds) {
  if (!Number.isFinite(seconds) || seconds <= 0) return "▶ Video";
  const total = Math.max(1, Math.round(seconds));
  const hours = Math.floor(total / 3600);
  const minutes = Math.floor(total / 60) % 60;
  const pad = (value) => String(value).padStart(2, "0");
  return (hours ? hours + ":" + pad(minutes) : minutes) + ":" + pad(total % 60);
}

function videoPreview(item, controls) {
  const video = node("video");
  video.controls = controls;
  video.muted = !controls;
  video.playsInline = true;
  video.preload = "metadata";
  video.onloadedmetadata = () => {
    if (video.duration > 0) video.currentTime = Math.min(0.1, video.duration / 2);
  };
  video.onerror = () => {
    if (video.hasAttribute("src")) {
      videoObserver.unobserve(video);
      video.replaceWith(node("span", "Preview unavailable"));
    }
  };
  const src = "/api/media/" + item.id;
  if (controls) video.src = src;
  else {
    video.dataset.src = src;
    videoObserver.observe(video);
  }
  return video;
}

document.addEventListener("keydown", (event) => {
  if (disconnecting) return;
  if (event.key !== "Escape" || !document.fullscreenElement?.matches(".media-frame")) return;
  event.preventDefault();
  document.fullscreenElement.querySelector(".fullscreen-toggle").click();
});

document.addEventListener("keydown", (event) => {
  if (disconnecting) return;
  if (![" ", "ArrowLeft", "ArrowRight"].includes(event.key)) return;
  if (event.defaultPrevented || event.isComposing || event.altKey || event.ctrlKey ||
      event.metaKey || event.shiftKey || event.target.isContentEditable ||
      event.target.matches?.("input:not(#fullscreen-select), textarea, select") ||
      document.querySelector("dialog[open]:not(#editor)")) return;

  const frame = document.fullscreenElement;
  if (event.key === " ") {
    const check = frame?.querySelector("#fullscreen-select");
    if (!check) return;
    event.preventDefault();
    // Native video controls can toggle playback on keyup.
    if (event.target.matches?.("video")) event.target.blur();
    if (!event.repeat) check.click();
    return;
  }

  const previous = event.key === "ArrowLeft";
  let button;
  if (frame) {
    button = frame.querySelectorAll(".fullscreen-arrow")[previous ? 0 : 1];
  } else if (editor.open) {
    if ($("edit-navigation").hidden) return;
    button = $(previous ? "edit-previous" : "edit-next");
  } else {
    button = $(previous ? "previous" : "next");
  }
  if (!button) return;
  event.preventDefault();
  button.click();
});

function mediaActions(item, choose) {
  const group = node("div", undefined, "media-actions");
  const trigger = node("button", "⋮", "secondary overlay-button");
  trigger.type = "button";
  trigger.title = "Media actions · " + item.title;
  trigger.setAttribute("aria-label", trigger.title);
  const menu = node("div", undefined, "media-menu");
  menu.popover = "auto";
  trigger.popoverTargetElement = menu;
  menu.ontoggle = (event) => {
    if (event.newState !== "open") return;
    const rect = trigger.getBoundingClientRect();
    menu.style.left = Math.max(4, rect.right - menu.offsetWidth) + "px";
    menu.style.top = (rect.bottom + menu.offsetHeight + 8 < window.innerHeight
      ? rect.bottom + 4 : Math.max(4, rect.top - menu.offsetHeight - 4)) + "px";
  };
  for (const operation of ["rotate-left", "rotate-right", item.trashed ? "restore" : "trash"]) {
    const button = node("button", changeLabels[operation], "secondary");
    button.type = "button";
    button.onclick = () => {
      menu.hidePopover();
      trigger.focus();
      choose(trigger, operation);
    };
    menu.append(button);
  }
  group.append(trigger, menu);
  return group;
}

function previewMedia(item) {
  if (isVideo(item)) return videoPreview(item, true);
  const image = node("img");
  image.alt = item.title;
  image.src = "/api/media/" + item.id;
  return image;
}

function syncFullscreenSelection() {
  const check = $("fullscreen-select");
  if (!check) return;
  check.checked = selected.has(check.value);
  check.disabled = migratingIds.has(check.value);
  const text = $("fullscreen-selection-text");
  const caption = check.disabled ? "migrating" : "Select item";
  if (text.textContent !== caption) text.textContent = caption;
}

function fullscreenNavigation(frame, item, thumbnail) {
  const label = node("label", undefined, "check fullscreen-selection");
  const check = node("input");
  check.type = "checkbox";
  check.id = "fullscreen-select";
  check.setAttribute("aria-keyshortcuts", "Space");
  label.title = "Toggle selection (Space)";
  const text = node("span");
  text.id = "fullscreen-selection-text";
  text.setAttribute("aria-live", "polite");
  label.append(check, text);
  frame.append(label);
  function showSelection(current, offset) {
    check.value = current.id;
    check.onchange = () => {
      setItemSelection(current, check, offset);
      check.blur();
    };
    syncFullscreenSelection();
  }
  showSelection(item, page.offset);
  let results = page;
  let index = results.items.findIndex((i) => i.id === item.id);
  if (index < 0) return () => label.remove();
  const original = frame.firstElementChild;
  const arrows = [-1, 1].map((step) => {
    const button = node("button", step < 0 ? "←" : "→", "fullscreen-arrow");
    button.type = "button";
    button.title = step < 0 ? "Previous item" : "Next item";
    button.setAttribute("aria-label", button.title);
    button.onclick = async () => {
      if (!thumbnail) return moveEditor(step);
      const target = results.offset + index + step;
      for (const arrow of arrows) arrow.disabled = true;
      try {
        if (!results.items[index + step]) {
          const offset = step > 0 ? target : Math.max(0, target + 1 - results.limit);
          const next = await api("items?" + itemsQuery(offset, results.limit));
          if (!button.isConnected || !next.items[target - offset]) return;
          results = next;
        }
        index = target - results.offset;
        const next = results.items[index];
        frame.firstElementChild.replaceWith(previewMedia(next));
        showSelection(next, results.offset);
        frame.dataset.rotation = next.rotation || 0;
        frame.querySelector(".fullscreen-toggle").setAttribute("aria-label", "Exit fullscreen · " + next.title);
      } catch (error) {
        message(error.message, true);
      } finally {
        update();
      }
    };
    frame.append(button);
    return button;
  });
  function update() {
    arrows[0].disabled = results.offset + index === 0;
    arrows[1].disabled = results.offset + index >= results.matched - 1;
  }
  update();
  return () => {
    label.remove();
    for (const arrow of arrows) arrow.remove();
    if (thumbnail && frame.firstElementChild !== original) {
      frame.firstElementChild.replaceWith(original);
      frame.dataset.rotation = item.rotation || 0;
    }
  };
}

function mediaFrame(item, media, thumbnail = false, existing) {
  // Removing the fullscreen element would force the browser out of fullscreen.
  const frame = existing ?? node("div", undefined, thumbnail ? "media-frame thumbnail" : "media-frame");
  frame.dataset.rotation = item.rotation || 0;
  frame.replaceChildren(media);
  if (thumbnail) {
    const preview = node("button", undefined, "open-preview");
    preview.type = "button";
    preview.setAttribute("aria-label", "Preview " + item.title);
    preview.onclick = () => edit([item.id]);
    if (isVideo(item)) {
      const label = node("span", videoDuration(media.duration), "video-label");
      preview.append(label);
      media.addEventListener("loadedmetadata", () => {
        label.textContent = videoDuration(media.duration);
      });
    }
    frame.append(preview);
  } else {
    // A quarter-turn swaps the intrinsic axes. Keep the overlay on the
    // visible media even when navigation reuses the fullscreen frame.
    frame.style.removeProperty("--rotated-ratio");
    const video = media.tagName === "VIDEO";
    media.addEventListener(video ? "loadedmetadata" : "load", () => {
      if (media.parentNode !== frame) return;
      const width = video ? media.videoWidth : media.naturalWidth;
      const height = video ? media.videoHeight : media.naturalHeight;
      if (width && height) frame.style.setProperty("--rotated-ratio", height / width);
    });
  }

  const toggle = node("button", undefined, "fullscreen-toggle overlay-button");
  toggle.type = "button";
  function update() {
    const active = document.fullscreenElement === frame;
    toggle.title = active ? "Exit fullscreen" : "View fullscreen";
    toggle.setAttribute("aria-label", toggle.title + " · " + item.title);
    toggle.textContent = active ? "×" : "⛶";
    if (thumbnail && isVideo(item)) {
      if (media.controls && !active) media.pause();
      media.controls = active;
      media.muted = !active;
    }
  }
  update();
  let cleanup;
  frame.onfullscreenchange = () => {
    cleanup?.();
    update();
    cleanup = document.fullscreenElement === frame ? fullscreenNavigation(frame, item, thumbnail) : null;
  };
  toggle.onclick = async () => {
    try {
      if (document.fullscreenElement === frame) await document.exitFullscreen();
      else await frame.requestFullscreen();
    } catch {
      message("Fullscreen is unavailable in this browser.", true);
    }
  };
  media.addEventListener("error", () => {
    if (!document.fullscreenElement && (media.tagName === "IMG" || media.hasAttribute("src")))
      toggle.remove();
  });
  const controls = node("div", undefined, "media-controls");
  controls.append(toggle);
  frame.append(controls);
  if (document.fullscreenElement === frame) frame.onfullscreenchange();
  return frame;
}

function thumbnail(item) {
  if (isVideo(item)) return mediaFrame(item, videoPreview(item, false), true);
  const image = node("img");
  image.alt = "";
  image.setAttribute("loading", "lazy");
  image.setAttribute("decoding", "async");
  image.addEventListener("error", () => {
    image.replaceWith(node("span", "Preview unavailable"));
  }, { once: true });
  image.src = "/api/media/" + item.id;
  return mediaFrame(item, image, true);
}

function updateEditNavigation() {
  const index = editing.length === 1 ? page.items.findIndex((i) => i.id === editing[0]) : -1;
  $("edit-navigation").hidden = index < 0;
  $("edit-previous").disabled = index < 0 || page.offset + index === 0;
  $("edit-next").disabled = index < 0 || page.offset + index >= page.matched - 1;
  return index;
}

async function showEditorError(error) {
  $("item-error").textContent = error.message;
  if (document.fullscreenElement) await document.exitFullscreen();
}

async function moveEditor(step, discard = false) {
  if (editForm.inert) return;
  const index = updateEditNavigation();
  const target = page.offset + index + step;
  if (index < 0 || target < 0 || target >= page.matched) return;
  if (!discard && hasUnsavedChanges()) {
    pendingStep = step;
    unsaved.showModal();
    return;
  }
  if (!page.items[index + step]) {
    editForm.inert = true;
    try {
      await load(step > 0 ? target : Math.max(0, target + 1 - pageSize(scale)));
    } catch (error) {
      await showEditorError(error);
      return;
    } finally {
      editForm.inert = false;
    }
  }
  const item = page.items[target - page.offset];
  if (item) edit([item.id]);
}

$("edit-previous").onclick = () => moveEditor(-1);
$("edit-next").onclick = () => moveEditor(1);

let sharedTags = [];
let mixedTags = new Set();
const removedMixedTags = new Set();
let mixedCategory = false;

function editLabels(items, summary) {
  const first = summary?.category ?? (items[0].category || "");
  mixedCategory = summary?.mixed ?? items.some((item) => (item.category || "") !== first);
  category.placeholder = mixedCategory ? "Multiple categories (unchanged)" : "Travel";
  category.value = mixedCategory ? "" : first;

  const counts = new Map(Object.entries(summary?.counts || {}));
  if (!summary) for (const item of items) {
    for (const tag of new Set((item.tags || []).map((value) => value.toLowerCase())))
      counts.set(tag, (counts.get(tag) || 0) + 1);
  }
  sharedTags = [];
  mixedTags = new Set();
  removedMixedTags.clear();
  for (const [tag, count] of counts) {
    if (count === items.length) sharedTags.push(tag);
    else mixedTags.add(tag);
  }
  $("mixed-tags-help").hidden = !mixedTags.size;
  tags.value = sharedTags.join(", ");
  $("all-tags").replaceChildren();
  updateTagList();
}

function bulkChanges() {
  const entered = new Set(enteredTags().map((tag) => tag.toLowerCase()));
  return {
    keepCategory: mixedCategory && !category.value.trim(),
    removeTags: [...sharedTags, ...removedMixedTags].filter((tag) => !entered.has(tag)),
  };
}

function edit(ids, fromSelection = false, summary) {
  editing = ids;
  editingSelection = fromSelection;
  updateEditNavigation();
  const item =
    ids.length === 1 ? page.items.find((i) => i.id === ids[0]) ?? selected.get(ids[0]) : null;
  $("edit-title").textContent = item
    ? item.name
    : `Edit ${ids.length} selected items`;
  $("media-details").hidden = !item;
  $("media-title").value = item?.title || "";
  $("media-title").placeholder = item?.name || "";
  $("media-description").value = item?.description || "";
  editLabels(item ? [item] : ids.map((id) => selected.get(id)), summary);
  if (item) $("details").replaceChildren("SHA-256: ", copyValue("SHA-256 hash", item.id));
  else $("details").textContent = "Shared values appear below. Leave a mixed category blank to keep each item’s category. Titles and descriptions stay unchanged.";
  $("item-error").textContent = item?.error || "";
  $("item-warnings").hidden = !item?.warnings?.length;
  $("warning-list").replaceChildren(...(item?.warnings || []).map((text) => node("li", text)));
  const fullscreen = document.fullscreenElement;
  const frame = fullscreen && $("preview").contains(fullscreen) ? fullscreen : undefined;
  if (!frame) $("preview").replaceChildren();
  $("preview-metadata").hidden = !item;
  $("selection-error").textContent = "";
  const check = $("edit-select");
  check.checked = !!item && selected.has(item.id);
  check.onchange = item ? () => {
    const current = page.items.find((i) => i.id === item.id) ?? item;
    setItemSelection(current, check);
    check.blur();
  } : null;
  $("date-field").hidden = true;
  $("media-date").required = false;
  $("edit-date").setAttribute("aria-expanded", "false");
  const date = item ? new Date(item.date) : null;
  const validDate = date && !Number.isNaN(date.getTime()) && date.getUTCFullYear() > 1;
  $("media-date-display").textContent = validDate ? date.toLocaleString() : "Date unavailable";
  $("media-date").value = validDate
    ? new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19)
    : "";
  $("media-size").textContent = item ? ` · ${(item.size / 1048576).toFixed(1)} MB` : "";
  if (item) {
    const preview = mediaFrame(item, previewMedia(item), false, frame);
    preview.querySelector(".media-controls").prepend(mediaActions(item, (_, operation) => {
      if ((operation === "trash" || operation === "restore") && hasUnsavedChanges() &&
          !window.confirm(changeLabels[operation] + " and discard unsaved edits?")) return;
      action(() => updateEditor("review", { id: item.id, action: operation }));
    }));
    if (!frame) $("preview").append(preview);
  }
  $("keep-local").hidden = !item?.conflict;
  $("use-cloud").hidden = $("keep-local").hidden;
  originalValues = editorValues();
  updateMigratingEditor();
  if (!editor.open) editor.showModal();
  editor.scrollTop = 0;
}
function jobSummary(job, eta = "") {
  let outcome = "finished";
  if (job.running && job.migrationWarning) outcome = "paused · waiting for AWS access";
  else if (job.running && job.request) outcome = job.request === "pause" ? "pausing after current item" : "stopping after current item";
  else if (job.running) outcome = job.duplicate ? "waiting for duplicate choice" : job.phase ? "running · " + job.phase : "running";
  else if (job.interruption) outcome = job.interruption === "pause" ? "paused" : "stopped";
  else if (job.cancelled) outcome = "cancelled";
  else if (job.error) outcome = "failed";
  else if (job.warnings) outcome = "finished with warnings";
  const parts = [job.kind + " " + outcome];
  if (eta) parts.push(eta);
  if (job.detail) parts.push(job.detail);
  if (job.running && job.fileProgress) parts.push(job.fileProgress);
  else if (job.total && (job.running || !job.detail)) {
    const unit = job.phase === "Applying capture dates" ? " matches checked" : "";
    parts.push(job.done + "/" + job.total + unit);
  }
  if (job.running && job.lastProgress && !job.duplicate && !job.migrationWarning) {
    const seconds = Math.floor(Date.now() / 1000) - job.lastProgress;
    if (seconds >= 10) parts.push("No progress reported for " + seconds + "s");
  }
  return parts.join(" · ");
}

function jobCounts(job) {
  const warnings = job.warnings ? job.warnings + (job.warnings === 1 ? " warning" : " warnings") : "";
  if (!job.batchCounts) return warnings;
  if (!warnings || job.batchCounts.startsWith("warnings=" + job.warnings + " ")) return job.batchCounts;
  return job.batchCounts + " · Job total: " + warnings;
}

// Only the live edge follows new output. Reading an older page or scrolling
// back keeps the current position even when the next poll arrives.
function logViewer(container) {
  const filterLabel = node("label", "Log level", "log-filter");
  const filter = node("select");
  for (const [value, text] of [
    ["", "All levels"],
    ["problems", "Warnings and errors"],
    ["warning", "Warnings"],
    ["error", "Errors"],
    ["info", "Info"],
    ["debug", "Debug"],
  ]) {
    const option = node("option", text);
    option.value = value;
    filter.append(option);
  }
  filterLabel.append(filter);
  const log = node("pre", "", "activity-log");
  log.tabIndex = 0;
  const controls = node("div", undefined, "log-pagination");
  const first = node("button", "First", "secondary");
  const previous = node("button", "Earlier", "secondary");
  const next = node("button", "Later", "secondary");
  const last = node("button", "Last", "secondary");
  last.title = "Go to the latest entries and follow new output";
  const label = node("span", "", "note");
  label.setAttribute("role", "status");
  controls.hidden = true;
  controls.append(first, previous, next, last, label);
  container.append(filterLabel, log, controls);
  let job, current = 1, pages = 0, request = 0;
  let following = true, resetScroll = false;
  function pagination() {
    first.disabled = previous.disabled = current <= 1;
    next.disabled = current >= pages;
    last.disabled = !pages || (following && current === pages);
    label.textContent = "Page " + current + " of " + pages +
      (following && job.running ? " · Following latest" : "");
    controls.hidden = !pages;
  }
  log.onscroll = () => {
    if (following && log.scrollHeight - log.scrollTop - log.clientHeight > 4) {
      following = false;
      pagination();
    }
  };
  async function read() {
    const token = ++request;
    const level = filter.value;
    const number = following && !level ? job.pages : current;
    const tail = following;
    if (!log.textContent) log.textContent = "Loading log…";
    try {
      const query = level ? "?" + new URLSearchParams({ level, tail }) : "";
      const data = await api("activity/" + job.id + "/" + number + query);
      if (token !== request || (tail && !following)) return;
      current = level ? Math.max(1, data.page) : number;
      pages = level ? data.pages : job.pages;
      const text = level ? data.text || "No log entries match this level." : data;
      const offset = resetScroll ? 0 : log.scrollTop;
      resetScroll = false;
      if (log.textContent !== text) log.textContent = text;
      log.scrollTop = following ? log.scrollHeight : offset;
    } catch (error) {
      if (token === request) log.textContent = "Cannot load log. " + error.message;
    } finally {
      if (token === request) pagination();
    }
  }
  function navigate(number, follow = false) {
    current = number;
    following = follow;
    resetScroll = true;
    pagination();
    return read();
  }
  first.onclick = () => navigate(1);
  previous.onclick = () => navigate(current - 1);
  next.onclick = () => navigate(current + 1);
  last.onclick = () => navigate(pages, true);
  filter.onchange = () => {
    pages = 0;
    if (!job.pages) return;
    log.textContent = "Loading log…";
    navigate(1, true);
  };
  return (update) => {
    job = update;
    filter.disabled = !job.pages;
    if (!job.pages) {
      request++;
      log.textContent = "Waiting for log entries…";
      controls.hidden = true;
      return;
    }
    read();
  };
}

let hiddenRunningJob;
let currentJob;
let estimateActivity;
let updateLog;
function renderActivity(job) {
  if (currentJob?.dismissed && currentJob.id === job.id) return;
  const changed = currentJob?.id !== job.id;
  const wasRunning = currentJob?.running;
  if (!job.running || !job.total || job.done >= job.total || job.request || job.duplicate || job.migrationWarning) {
    estimateActivity = null;
  } else if (!estimateActivity || changed || currentJob.phase !== job.phase || currentJob.total !== job.total) {
    // Start with one second per item plus transfer time at 5 MiB/s for migrations.
    const bytesPerItem = (job.migrationBytes || 0) / job.total;
    estimateActivity = progressEstimate(1 + bytesPerItem / (5 * 1024 * 1024));
  }
  currentJob = job;
  const temporarilyHidden = job.running && hiddenRunningJob === job.id && !job.duplicate;
  $("show-activity").hidden = !temporarilyHidden;
  $("activity").hidden = !job.id || job.dismissed === true || temporarilyHidden;
  if (changed) {
    $("job-details").open = !!job.id && !job.dismissed &&
      sessionStorage.getItem("expanded-job") === job.id;
    $("job-log").replaceChildren();
    updateLog = null;
  }
  if (!job.id || job.dismissed) return;
  const summary = jobSummary(job, estimateActivity?.(job.done, job.total));
  if ($("job").textContent !== summary) $("job").textContent = summary;
  const counts = jobCounts(job);
  if ($("job-counts").textContent !== counts) $("job-counts").textContent = counts;
  $("job-counts").hidden = !counts;
  const file = job.running ? job.currentFile || "" : "";
  const step = job.running ? job.fileStep || "" : "";
  if ($("job-name").textContent !== file) $("job-name").textContent = file;
  if ($("job-step").textContent !== step) $("job-step").textContent = step;
  $("job-file").hidden = !file && !step;
  $("cleanup-hint").hidden = job.kind !== "Migrate selection" || job.running ||
    !!(job.interruption || job.cancelled || job.error || job.warnings);
  $("job").classList.toggle("error", !!job.error);
  $("job-error").textContent = [job.error, job.historyError].filter(Boolean).join(" ");
  $("job-error").hidden = !$("job-error").textContent;
  $("activity-dismiss").textContent = job.running ? "Dismiss for now" : "Dismiss";
  $("activity-dismiss").title = job.running ? "Keep working in the background and show the result when finished" : "Dismiss activity";
  $("migration-controls").hidden = !job.running || !!job.migrationWarning || job.kind !== "Migrate selection";
  $("resume-paused").hidden = job.interruption !== "pause" || $("pending-migrations").hidden;
  $("pause-migration").hidden = $("stop-migration").hidden = !!job.request;
  $("continue-migration").hidden = !job.request;
  $("poll-label").hidden = !job.running;
  $("progress").hidden = !job.running;
  $("progress").max = Math.max(1, job.total);
  if (!job.total) $("progress").removeAttribute("value");
  else $("progress").value = job.done;
  if ($("job-details").open && (job.running || wasRunning)) updateLog?.(job);
}
$("job-details").ontoggle = () => {
  if (!$("job-details").open) {
    sessionStorage.removeItem("expanded-job");
    return;
  }
  sessionStorage.setItem("expanded-job", currentJob.id);
  updateLog ??= logViewer($("job-log"));
  updateLog(currentJob);
};
$("show-activity").onclick = () => {
  hiddenRunningJob = null;
  renderActivity(currentJob);
};
$("activity-dismiss").onclick = () =>
  action(async () => {
    if (currentJob.running) {
      hiddenRunningJob = currentJob.id;
      renderActivity(currentJob);
      return;
    }
    const job = await api("activity/" + currentJob.id + "/dismiss", {});
    if (currentJob.id === job.id) renderActivity(job);
  });
$("activity-history").onclick = async () => {
  const list = $("history-list");
  list.textContent = "Loading activity…";
  $("history").showModal();
  try {
    const jobs = await api("activity");
    list.textContent = jobs.length ? "" : "No completed activity yet.";
    for (const job of jobs) {
      const row = node("details");
      const summary = node("summary", jobSummary(job));
      const counts = jobCounts(job);
      if (counts) summary.append(node("span", counts, "muted"));
      summary.append(node("span", new Date(job.started).toLocaleString(), "note"));
      row.append(summary);
      for (const error of [job.error, job.historyError]) {
        if (error) row.append(node("p", error, "error"));
      }
      let viewer;
      row.ontoggle = () => {
        if (!row.open) return;
        viewer ??= logViewer(row);
        viewer(job);
      };
      list.append(row);
    }
  } catch (error) {
    list.textContent = "Cannot load activity history. " + error.message;
  }
};


// A status poll can advance the queue without changing the gallery data.
function setMigratingItems(ids) {
  const previous = migratingIds;
  migratingIds = new Set(ids);
  for (const { id } of page.items) {
    if (previous.has(id) !== migratingIds.has(id)) updateMigratingCard(id, migratingIds.has(id));
  }
  if (ids.some(id => selected.has(id))) deselectItems(ids);
  else selectionState();
  if (editor.open) updateMigratingEditor();
}
function updateMigratingCard(id, locked) {
  const card = $("select-item-" + id)?.closest(".card");
  if (!card) return;
  card.classList.toggle("migrating", locked);
  const badge = card.querySelector(".badge");
  badge.hidden = locked;
  if (locked) badge.after(node("span", "migrating", "badge migrating"));
  else card.querySelector(".badge.migrating")?.remove();
  for (const control of card.querySelectorAll("input, button")) {
    control.disabled = locked || (busy && control.matches(".review input"));
  }
  if (locked) suspendMedia(card);
}
function suspendMedia(container) {
  const fullscreen = document.fullscreenElement;
  if (fullscreen && container.contains(fullscreen)) document.exitFullscreen().catch(() => {});
  for (const video of container.querySelectorAll("video")) if (!video.paused) video.pause();
  for (const menu of container.querySelectorAll(".media-menu")) menu.hidePopover?.();
}
function updateMigratingEditor() {
  const locked = editing.some(id => migratingIds.has(id));
  if (!locked && $("edit-migrating").hidden) return;
  $("edit-migrating").hidden = !locked;
  $("save-unsaved").disabled = locked;
  for (const section of editForm.querySelectorAll(":scope > :not(.section-head)")) {
    section.inert = locked;
    for (const control of section.querySelectorAll("input, textarea, button")) control.disabled = locked;
  }
  if (locked) suspendMedia(editForm);
}

const migrationWarning = $("migration-warning");
attachCopy($("migration-command"), "AWS sign-in command");
bindDismissal(migrationWarning);
$("review-warning").onclick = () => migrationWarning.showModal();
function showMigrationWarning(job) {
  const warning = job.migrationWarning;
  $("review-warning").hidden = !job.running || !warning;
  if (!job.running || !warning) {
    if (migrationWarning.open) migrationWarning.close();
    return;
  }
  if (migrationWarning.dataset.warning === warning.id) return;
  const repeated = migrationWarning.open;
  hiddenRunningJob = null;
  $("activity").hidden = false;
  $("show-activity").hidden = true;
  migrationWarning.dataset.warning = warning.id;
  $("migration-login").hidden = warning.reason !== "sso";
  $("migration-cause").textContent = {
    sso: "Your AWS SSO session has expired or is invalid.",
    credentials: "AWS credentials could not be verified. Refresh them on the computer running Photo Copy.",
    connection: "Photo Copy could not reach AWS. Check the network connection and retry when AWS is available.",
  }[warning.reason];
  $("migration-response").textContent = repeated ? "Migration is still paused. Check AWS access and try again." : "";
  if (!repeated) migrationWarning.showModal();
}
async function answerMigrationWarning(action) {
  if (action === "stop" && !window.confirm("Stop migration and discard the remaining queue? Completed uploads stay in place.")) return;
  const retry = $("migration-retry"), stop = $("migration-abort");
  retry.disabled = stop.disabled = true;
  const warning = migrationWarning.dataset.warning;
  try {
    await api("migrations/control", { job: currentJob.id, warning, action });
    await status();
  } catch (error) {
    if (migrationWarning.dataset.warning === warning) $("migration-response").textContent = error.message;
  } finally {
    retry.disabled = stop.disabled = false;
  }
}
$("migration-retry").onclick = () => answerMigrationWarning("retry");
$("migration-abort").onclick = () => answerMigrationWarning("stop");

for (const command of ["pause", "stop", "continue"]) {
  $(command + "-migration").onclick = () => action(async () => {
    const job = currentJob.id;
    if (command === "stop" && !window.confirm(
      "Stop after the current item? Completed uploads stay in place. The remaining queue, including retries, will be discarded.")) return;
    await api("migrations/control", { job, action: command });
    await status();
  });
}
const previewForm = $("preview-settings");
const previewDefaults = {thumbnailSize: 256, thumbnailQuality: 65, previewSize: 1024, previewQuality: 75};
let previewSaved, previewWorking = false, previewSample;
function previewChoices() {
  return Object.fromEntries(Object.keys(previewDefaults).map(key =>
    [key, previewForm.elements.namedItem(key).valueAsNumber]));
}
function showPreviewChoices(values) {
  for (const key of Object.keys(previewDefaults)) previewForm.elements.namedItem(key).value = values[key];
  previewSample = null;
}
function previewFeedback(text, failed = false) {
  $("preview-feedback").textContent = text;
  $("preview-feedback").classList.toggle("error", failed);
}
function previewBytes(n) {
  const scale = n >= 1e9 ? 1e9 : n >= 1e6 ? 1e6 : 1e3;
  return (n / scale).toLocaleString(undefined, {maximumFractionDigits: 2}) +
    (scale === 1e9 ? " GB" : scale === 1e6 ? " MB" : " KB");
}
function updatePreviewEstimate() {
  if ($("preview-panel").hidden) return;
  const cfg = previewChoices();
  $("preview-fields").disabled = previewWorking;
  const valid = [...$("preview-fields").querySelectorAll("input")].every(input => input.validity.valid);
  const changed = !previewSaved || Object.keys(cfg).some(key => cfg[key] !== previewSaved.settings[key]);
  const locked = previewWorking || busy;
  $("preview-reload").disabled = previewWorking;
  $("preview-defaults").disabled = previewWorking;
  $("preview-save").disabled = locked || !valid || (!changed && !!previewSaved?.etag);
  $("preview-sample").disabled = locked || !valid || !(selected.size || page.items.length);
  $("downsample").disabled = locked || selecting || !selected.size || changed;
  const out = $("preview-estimate");
  if (!valid) {
    out.textContent = "Use 96–320 px for the grid, 400–1280 px for the viewer and quality 1–100.";
    return;
  }
  const migrating = currentJob?.running && currentJob.kind === "Migrate selection";
  let count = page.matched, bytes = page.matchedBytes, scope = "matching items";
  if (migrating) {
    count = currentJob.total;
    scope = "items in this migration";
    bytes = currentJob.migrationBytes;
  } else if (selected.size) {
    count = selected.size;
    scope = "selected items";
    bytes = 0;
    for (const item of selected.values()) bytes += item.size;
  }
  // Illustrative 4:3 image model. Measured samples replace both estimates.
  const estimate = (size, q) => size * size * .75 * (q === 100 ? 1.5 : .08 * Math.pow(2, (q - 75) / 24));
  const grid = previewSample ? previewSample.thumbnail / previewSample.count : estimate(cfg.thumbnailSize, cfg.thumbnailQuality);
  const viewer = previewSample ? previewSample.preview / previewSample.count : estimate(cfg.previewSize, cfg.previewQuality);
  const total = (grid + viewer) * count;
  const label = count ? "About " + previewBytes(total) + " for " + count.toLocaleString() + " " + scope +
    (bytes ? " · " + (total / bytes * 100).toFixed(2) + "% of " + previewBytes(bytes) + " of originals" : "")
    : "About " + previewBytes(grid + viewer) + " per item";
  const basis = previewSample ? "Based on " + previewSample.count + " local photos." :
    "Rough estimate for 4∶3 images. Test local photos for a closer estimate.";
  out.replaceChildren(node("strong", label), node("span",
    previewBytes(grid) + " grid + " + previewBytes(viewer) + " viewer per item. " + basis +
    " Excludes old versions. " + (changed && previewSaved ? "Unsaved changes." : ""), "note"));
}
async function syncPreviewSettings(save = false) {
  previewWorking = true;
  const body = save ? {settings: previewChoices(), etag: previewSaved?.etag || ""} : undefined;
  previewFeedback(save ? "Saving to S3…" : "Loading from S3…");
  updatePreviewEstimate();
  try {
    previewSaved = await api("previews/settings", body);
    showPreviewChoices(previewSaved.settings);
    previewFeedback(previewSaved.etag ? "Settings saved in S3." : "Using recommended defaults. Save to store them in S3.");
  } catch (error) {
    previewFeedback(error.message, true);
  } finally {
    previewWorking = false;
    updatePreviewEstimate();
  }
}
previewForm.oninput = () => { previewSample = null; updatePreviewEstimate(); };
previewForm.onsubmit = event => { event.preventDefault(); return syncPreviewSettings(true); };
$("preview-defaults").onclick = () => { showPreviewChoices(previewDefaults); updatePreviewEstimate(); };
$("preview-reload").onclick = () => syncPreviewSettings();
$("preview-sample").onclick = async () => {
  const ids = selected.size ? [...selected.keys()] : page.items.map(item => item.id);
  const sample = Array.from({length: Math.min(12, ids.length)}, (_, i) =>
    ids[Math.floor(i * ids.length / Math.min(12, ids.length))]);
  previewWorking = true;
  updatePreviewEstimate();
  previewFeedback("Encoding up to five local photos without uploading…");
  try {
    previewSample = await api("previews/sample", {ids: sample, settings: previewChoices()});
    previewFeedback("Sample complete. No files were uploaded.");
  } catch (error) {
    previewFeedback(error.message, true);
  } finally {
    previewWorking = false;
    updatePreviewEstimate();
  }
};

let activeQueue;
let statusRequest = 0;
async function status() {
  const request = ++statusRequest;
  const s = await api("status");
  if (request !== statusRequest) return;
  busy = s.job.running === true;
  $("cleanup").disabled = !s.workspace;
  $("cleanup").dataset.workspace = s.workspace;
  if (busy && resumeDialog.open) resumeDialog.close();
  if (busy && s.job.remaining) {
    // Fetch queue membership once per job, then release completed items by position.
    if (activeQueue?.job !== s.job.id) {
      const ids = await api("migrations/active?job=" + encodeURIComponent(s.job.id));
      if (request !== statusRequest) return;
      activeQueue = { job: s.job.id, ids: ids || [], offset: 0 };
      setMigratingItems(activeQueue.ids);
    }
    while (activeQueue.ids.length - activeQueue.offset > s.job.remaining) {
      const id = activeQueue.ids[activeQueue.offset++];
      migratingIds.delete(id);
      updateMigratingCard(id, false);
    }
    if (editor.open) updateMigratingEditor();
  } else {
    activeQueue = null;
    const pending = busy ? s.job.migratingIds : null;
    if (pending || migratingIds.size) setMigratingItems(pending || []);
  }
  $("pending-migrations").disabled = busy;
  renderActivity(s.job);
  if (busy && !Number($("poll").value) && timer == null) schedule();
  showDuplicate(s.job.duplicate);
  showMigrationWarning(s.job);
  await loadSources(s.takeoutDirectory);
  if (request !== statusRequest) return;
  if (!viewKey) {
    restoreView(s.library);
    restoringSelection = restoreSelection(s.workspaceId);
  }
  await restoringSelection;
  if (request !== statusRequest) return;
  $("review-storage").disabled = busy;
  $("connected-backups").hidden = !s.cloud;
  const showGallery = s.cloud && s.catalogVersion === 2;
  if (showGallery && $("gallery-setup").hidden && $("storage-disclosure").open) loadGalleryConfig();
  $("gallery-setup").hidden = !showGallery;
  const loadPreviews = showGallery && $("preview-panel").hidden;
  $("preview-panel").hidden = !showGallery;
  if (loadPreviews) syncPreviewSettings();
  else updatePreviewEstimate();
  $("downsample").hidden = !showGallery;
  $("backfill").hidden = !showGallery;
  $("backfill").disabled = busy;
  const installer = s.posterInstaller?.name;
  $("poster-tools").hidden = !showGallery || !s.posterInstaller;
  $("poster-help").textContent = installer
    ? "Video previews need FFmpeg. Photo previews work without it."
    : "Video previews need FFmpeg. Install it on this computer and add it to PATH, or install Homebrew on macOS to enable installation here.";
  $("install-ffmpeg").hidden = !installer;
  $("install-ffmpeg").disabled = busy;
  $("install-ffmpeg").dataset.installer = installer || "";
  for (const el of document.querySelectorAll(".storage-setup-fields")) el.hidden = !!s.cloud;
  for (const el of document.querySelectorAll(".storage-current")) el.hidden = !s.cloud;
  $("catalog-version").disabled = !!s.cloud || busy;
  if (s.cloud) {
    if (!snapshotTarget) resetCredentialStatus(true);
    snapshotTarget = { table: s.table, region: s.region };
    $("current-bucket").textContent = s.bucket;
    $("current-prefix").textContent = s.prefix;
    $("current-region").textContent = s.region;
    $("current-table").textContent = s.table;
    $("current-library").textContent = s.library;
    $("current-format").textContent = s.catalogVersion === 2 ? "v2 · s3-photo-gallery" : "v1 · legacy";
    $("catalog-version").value = String(s.catalogVersion || 1);
  }
  $("storage-binding").textContent = s.cloud
    ? "Use a separate workspace to connect a different bucket or table."
    : "";
  $("destination").textContent = s.cloud
    ? `${s.library} · ${s.bucket} / ${s.table} · ${s.catalogVersion === 2 ? "v2 · s3-photo-gallery" : "v1 · legacy"}`
    : s.library + " · Offline organization";
  $("refresh").dataset.cloud = s.cloud ? "yes" : "";
  $("refresh").disabled = busy || !s.cloud;
  $("import-selected").disabled = busy || !savedSources.active;
  $("save-source").disabled = busy;
  $("takeout-source").disabled = busy;
  if (busy) {
    await load(page.offset, scale, null, true);
  } else if (s.job.id && s.job.id !== lastFinishedJob) {
    await load();
    lastFinishedJob = s.job.id;
    if (s.cloud && s.job.kind === "Migrate selection") {
      const batches = await api("migrations/pending");
      $("pending-migrations").hidden = !batches.length;
      $("resume-paused").hidden = !batches.length || s.job.interruption !== "pause";
    }
  }
  selectionState();
}
function schedule() {
  clearTimeout(timer);
  timer = null;
  if (disconnecting) return;
  const needsUpdates = busy && ["Import Takeout", "Migrate selection"].includes(currentJob.kind);
  const delay = Number($("poll").value) || (needsUpdates ? 2000 : 0);
  if (delay)
    timer = setTimeout(async () => {
      await action(status);
      schedule();
    }, delay);
}
async function loadSources(legacyPath = "") {
  const settings = await api("sources");
  const signature = JSON.stringify(settings);
  if (signature === sourceSignature) return;
  const firstLoad = !sourceSignature;
  sourceSignature = signature;
  savedSources = settings;
  const filter = $("source-filter").value;
  for (const [id, heading] of [
    ["takeout-source", "Add a source below"],
    ["source-filter", "All sources"],
  ]) {
    const blank = node("option", heading);
    blank.value = "";
    $(id).replaceChildren(
      blank,
      ...settings.sources.map((s) => {
        const option = node("option", s.name);
        option.value = s.id;
        return option;
      }),
    );
  }
  $("takeout-source").value = settings.active;
  $("source-filter").value = filter;
  const current = settings.sources.find((s) => s.id === settings.active);
  $("source-path").replaceChildren(current?.path
    ? copyValue("source path", current.path)
    : "No source selected. Save an export directory below.");
  if (firstLoad && !$("takeout").value && !settings.sources.length)
    $("takeout").value = legacyPath;
}
$("source-form").addEventListener("submit", (e) => {
  e.preventDefault();
  action(async () => {
    await api("sources", {
      name: $("source-name").value,
      path: $("takeout").value,
    });
    await status();
    clearSelection();
    $("source-filter").value = savedSources.active;
    await load(0);
    message("Source saved and selected. Import when ready.");
  });
});
$("takeout-source").onchange = () =>
  action(async () => {
    const previous = savedSources.active;
    if (!$("takeout-source").value) {
      $("takeout-source").value = previous;
      $("source-name").focus();
      return;
    }
    try {
      await api("sources/select", { id: $("takeout-source").value });
      await status();
      clearSelection();
      $("source-filter").value = savedSources.active;
      await load(0);
      message(
        "Source selected. Existing tags and migration progress are retained.",
      );
    } catch (error) {
      $("takeout-source").value = previous;
      throw error;
    }
  });
const duplicateDialog = $("duplicate");
let answering = false;
function mediaPath(path) {
  const [, id, ...parts] = path.split("/");
  const source = savedSources.sources.find((entry) => entry.id === id);
  return source && path.startsWith("sources/") ? [source.name, ...parts].join(" / ") : path;
}
function showDuplicate(prompt) {
  if (!prompt) {
    if (duplicateDialog.open) duplicateDialog.close();
    return;
  }
  if (duplicateDialog.open && duplicateDialog.dataset.id === prompt.id) return;
  duplicateDialog.dataset.id = prompt.id;
  $("incoming-file").textContent = mediaPath(prompt.incoming);
  $("existing-file").textContent = mediaPath(prompt.existing);
  $("renamed-file").textContent = mediaPath(prompt.rename);
  $("duplicate-error").textContent = "";
  if (!duplicateDialog.open) duplicateDialog.showModal();
}
async function answerDuplicate(choice) {
  if (answering) return;
  answering = true;
  const id = duplicateDialog.dataset.id;
  try {
    await api("import/choice", { id, choice });
    if (duplicateDialog.dataset.id === id) duplicateDialog.close();
    await status();
  } catch (error) {
    $("duplicate-error").textContent = error.message;
  } finally {
    answering = false;
  }
}
for (const choice of ["replace", "rename", "cancel"]) {
  $(choice + "-duplicate").onclick = () => answerDuplicate(choice);
}
bindDismissal(duplicateDialog, () => answerDuplicate("cancel"));

const importDialog = $("import-confirm");
let importPlan;
let requestingImport = false;

async function startImport(plan, mode) {
  if (requestingImport) return;
  requestingImport = true;
  $("combine-import").disabled = $("confirm-import").disabled = true;
  const issue = $("import-confirm-error");
  issue.hidden = true;
  try {
    await api("import", { sourceId: plan.sourceId, mode });
    if (mode === "clean") {
      ++loadSequence;
      duplicateScan?.abort();
      $("duplicate-scan").hidden = true;
      loadingPage = false;
      clearSelection();
      $("filters").reset();
      renderSorts();
      page.offset = 0;
      $("cards").replaceChildren();
      $("cards").scrollTop = 0;
      selectionState();
    }
    if (importDialog.open) importDialog.close();
    message("");
    await status();
  } catch (error) {
    if (!importDialog.open) throw error;
    issue.textContent = error.message;
    issue.hidden = false;
  } finally {
    requestingImport = false;
    $("combine-import").disabled = $("confirm-import").disabled = false;
  }
}
$("import-selected").onclick = () =>
  action(async () => {
    if (requestingImport || importDialog.open) return;
    const plan = await api("import/plan");
    if (plan.sourceId !== savedSources.active || importDialog.open) return;
    if (!plan.replace) {
      await startImport(plan, "");
      return;
    }
    importPlan = plan;
    $("import-confirm-error").hidden = true;
    $("import-confirm-message").textContent =
      `This workspace already contains data. Choose how to import “${plan.sourceName}”.`;
    importDialog.showModal();
  });
$("confirm-import").onclick = () => action(() => startImport(importPlan, "clean"));
$("combine-import").onclick = () => action(() => startImport(importPlan, "combine"));
function cancelImport() {
  if (!requestingImport) importDialog.close();
}
$("cancel-import").onclick = cancelImport;
bindDismissal(importDialog, cancelImport);
importDialog.addEventListener("close", () => {
  importPlan = null;
  if (!$("import-selected").disabled) $("import-selected").focus();
});
const sortFields = [["album", "Album + number"], ["category", "Category"], ["mediaType", "Media type"], ["migration", "Migration state"], ["size", "Size"], ["timestamp", "Timestamp"], ["title", "Title"]];
function refreshFilters() {
  $("cards").scrollTop = 0;
  clearSelection();
  action(() => load(0));
}
function renderSorts() {
  const container = $("sorts");
  container.replaceChildren();
  sorts.forEach((sort, index) => {
    const row = node("div", undefined, "sort-row");
    const label = node("label", index === 0 ? "Sort by" : "Then by");
    const field = node("select");
    field.setAttribute("aria-label", "Sort field " + (index + 1));
    for (const [value, text] of sortFields) {
      if (value !== sort.field && sorts.some((s) => s.field === value)) continue;
      const option = node("option", text); option.value = value; field.append(option);
    }
    field.value = sort.field;
    field.onchange = () => {
      sort.field = field.value;
      if (sort.field === "album") sort.direction = "asc";
      renderSorts();
      refreshFilters();
    };
    const direction = node("select");
    direction.setAttribute("aria-label", "Sort direction " + (index + 1));
    for (const [value, text] of [["asc", "Ascending"], ["desc", "Descending"]]) {
      const option = node("option", text); option.value = value; direction.append(option);
    }
    direction.value = sort.direction;
    direction.onchange = () => { sort.direction = direction.value; refreshFilters(); };
    label.append(field); row.append(label, direction);
    const remove = node("button", "×", "secondary"); remove.type = "button";
    remove.setAttribute("aria-label", "Remove sort " + (index + 1));
    remove.disabled = sorts.length === 1;
    remove.onclick = () => { sorts.splice(index, 1); renderSorts(); refreshFilters(); };
    row.append(remove);
    if (index === sorts.length - 1 && sorts.length < sortFields.length) {
      const add = node("button", "+", "secondary"); add.type = "button"; add.setAttribute("aria-label", "Add sort");
      add.onclick = () => { sorts.push({ field: sortFields.find(([value]) => !sorts.some((s) => s.field === value))[0], direction: "asc" }); renderSorts(); refreshFilters(); };
      row.append(add);
    }
    container.append(row);
  });
}
renderSorts();
$("clear-filters").onclick = () => {
  $("filters").reset();
  renderSorts();
  refreshFilters();
};
$("filters").addEventListener("submit", (e) => e.preventDefault());
$("filters").addEventListener("input", (e) => {
  if (e.target.closest("#sorts")) return;
  if (e.target === $("album-filter") && e.target.value && sorts[0].field !== "album") {
    sorts = [{ field: "album", direction: "asc" }, ...sorts.filter((sort) => sort.field !== "album")];
    renderSorts();
  }
  refreshFilters();
});
$("reload").onclick = () =>
  action(async () => {
    await status();
    await load();
  });
$("install-ffmpeg").onclick = () =>
  action(async () => {
    const installer = $("install-ffmpeg").dataset.installer;
    if (!installer || !window.confirm(`Install FFmpeg and its dependencies on this computer using ${installer}? You may need to approve a system prompt. After installation, run Backfill gallery previews for existing videos.`)) return;
    await api("previews/install", { installer });
    await status();
  });
$("downsample").onclick = () =>
  action(async () => {
    const ids = [...selected.keys()];
    if (!window.confirm("Downsample thumbnails for " + ids.length.toLocaleString() +
      " selected items? This applies the saved settings to ready previews only when the replacement is smaller. Previously compressed previews need verified local originals. Matching previews are skipped. Originals are untouched. This clears undo and redo history and cannot be undone here. Cloud charges apply. Versioned buckets retain billable old versions until removed or expired.")) return;
    await api("previews/downsample", { ...selectionPayload(ids), confirmed: true });
    await status();
  });
$("backfill").onclick = () =>
  action(async () => {
    if (!window.confirm("Generate missing gallery previews across this library, including cloud Trash? Photo Copy uses verified local files first and downloads other originals from S3. Cloud requests, storage and data transfer may incur charges.")) return;
    await api("previews/backfill", { confirm: true });
    await status();
  });
$("refresh").onclick = () =>
  action(async () => {
    message("Starting cloud refresh…");
    await api("refresh", {});
    message("");
    await status();
  });
function resizeThumbnails(zoom) {
  const limit = pageSize(zoom);
  const gallery = $("cards");
  const index = Math.max(0, [...gallery.children].findIndex(
    (card) => card.offsetTop + card.offsetHeight > gallery.scrollTop,
  ));
  const offset = Math.floor((page.offset + index) / limit) * limit;
  action(() => load(offset, zoom, page.items[index]?.id));
}
for (const suffix of ["", "-top"]) {
  $("page-size" + suffix).onchange = (event) => {
    fixedSize = Number(event.target.value);
    resizeThumbnails(scale);
  };
  $("smaller" + suffix).onclick = () => resizeThumbnails(scale * 2);
  $("larger" + suffix).onclick = () => resizeThumbnails(scale / 2);

  const lastOffset = () => Math.max(0, page.matched - page.limit);
  const jump = (offset) => action(() => load(offset));
  $("previous" + suffix).onclick = () => {
    // The full final page can overlap the preceding aligned page.
    const previous = page.offset === lastOffset()
      ? Math.floor((page.offset - 1) / page.limit) * page.limit
      : page.offset - page.limit;
    jump(Math.max(0, previous));
  };
  $("next" + suffix).onclick = () => jump(Math.min(lastOffset(), page.offset + page.limit));
  $("first" + suffix).onclick = () => jump(0);
  $("last" + suffix).onclick = () => jump(lastOffset());
  const slider = $("slider" + suffix);
  slider.oninput = () => showRange(suffix, Number(slider.value));
  slider.onchange = () => jump(Number(slider.value) - 1);
  const start = $("start" + suffix);
  start.onfocus = () => start.select();
  start.oninput = () => {
    const value = Number(start.value);
    start.setCustomValidity(/^\d+$/.test(start.value) && value >= 1 && value <= lastOffset()
      ? "" : "Enter a whole number from 1 to " + lastOffset() + ".");
  };
  start.onkeydown = (event) => {
    if (event.key === "Escape") {
      start.value = page.offset + 1;
      start.setCustomValidity("");
      start.blur();
    }
    if (event.key === "Enter" && start.reportValidity()) start.blur();
  };
  start.onchange = () => {
    start.oninput();
    if (start.checkValidity()) jump(Number(start.value) - 1);
    else {
      start.value = page.offset + 1;
      start.setCustomValidity("");
    }
  };
}
window.addEventListener("resize", () => {
  if (!disconnecting && viewKey && page.limit !== pageSize(scale)) action(() => load());
});
$("select-page").onchange = (e) => {
  e.target.blur();
  const selectable = selectableItems();
  if (e.target.checked && !snapshot && selected.size + selectable.filter((i) => !selected.has(i.id)).length > 640) {
    e.target.checked = false;
    message("Use Select all matching items to select more than 640.", true);
    return;
  }
  for (const i of selectable) {
    if (e.target.checked) selectItem(i);
    else selected.delete(i.id);
  }
  for (const input of $("cards").querySelectorAll(".select-item"))
    input.checked = selected.has(input.id.slice("select-item-".length));
  saveSelection();
  selectionState();
};
function deselectItems(ids) {
  // Preserve other items the user selected while the request was in flight.
  for (const id of ids) selected.delete(id);
  if (editor.open && editing.length === 1) $("edit-select").checked = selected.has(editing[0]);
  syncSelection();
}
async function reviewSelection(operation) {
  const ids = [...selected.keys()];
  const origin = selectionOrigin();
  if (!confirmChange(changeLabels[operation], ids.length)) return;
  await api("review", { ...selectionPayload(ids), confirmed: true, action: operation });
  selectionReturn = origin;
  deselectItems(ids);
  message("");
  await load();
}
$("mark-duplicates").onclick = () => action(async () => {
  const operation = $("mark-duplicates").dataset.action;
  const count = selected.size;
  await reviewSelection(operation);
  message(operation === "mark-duplicates"
    ? `Linked ${count} items. Review them under Status → Duplicates only.`
    : `Manual ${count === 2 ? "link" : "links"} removed. Matching content still groups automatically.`);
});
$("ready-selection").onclick = () => action(() => reviewSelection("ready"));
$("trash-selection").onclick = () => action(() =>
  reviewSelection((snapshot?.trashed ?? [...selected.values()].some((item) => item.trashed)) ? "restore" : "trash"));
$("labels").onclick = () => action(async () => {
  const ids = [...selected.keys()];
  const original = snapshot;
  let labels;
  if (original && ids.length <= 640) {
    const items = await api("selection", { ids, trashed: original.trashed });
    if (items.length !== ids.length) throw new Error("Selection changed. Select items again.");
    if (original !== snapshot) return;
    for (const item of items) if (selected.has(item.id)) selected.set(item.id, item);
  } else if (original) {
    labels = await api("selection/labels", selectionPayload(ids));
  }
  if (original === snapshot && ids.length === selected.size && ids.every(id => selected.has(id)))
    edit(ids, true, labels);
});
$("migrate").onclick = () =>
  action(async () => {
    const ids = [...selected.keys()];
    if (ids.length > 640) {
      const size = ids.reduce((sum, id) => sum + selected.get(id).size, 0);
      if (!window.confirm("Migrate " + ids.length.toLocaleString() + " items (" +
        size.toLocaleString() + " bytes) to " + $("destination").textContent +
        "? This includes unreviewed items. Migration cannot be undone and clears undo and redo history.")) return;
    }
    message("Starting migration…");
    const origin = selectionOrigin();
    await api("migrate", { ...selectionPayload(ids), confirmed: true });
    selectionReturn = origin;
    setMigratingItems(ids);
    message("");
    await status();
  });
function bindDismissal(dialog, dismiss = () => dialog.close()) {
  dialog.querySelector(".dialog-close").onclick = dismiss;
  dialog.addEventListener("cancel", (event) => {
    event.preventDefault();
    dismiss();
  });
  // Backdrop events target the dialog itself, just like clicks on its padding.
  function outside(event) {
    if (event.target !== dialog) return false;
    const rect = dialog.getBoundingClientRect();
    return event.clientX < rect.left || event.clientX > rect.right ||
      event.clientY < rect.top || event.clientY > rect.bottom;
  }
  let startedOutside = false;
  dialog.addEventListener("pointerdown", (event) => {
    startedOutside = outside(event);
  });
  dialog.addEventListener("click", (event) => {
    if (startedOutside && outside(event)) dismiss();
    startedOutside = false;
  });
}

const tags = $("tags");
const editor = $("editor");
const editForm = $("edit-form");
const unsaved = $("unsaved");
let originalValues;

function editorValues() {
  return [$("media-title"), $("media-description"), $("category"), tags, $("media-date")].map(
    (field) => field.value,
  );
}

$("edit-date").onclick = () => {
  const opening = $("date-field").hidden;
  if (!opening && !$("media-date").value) $("media-date").value = originalValues[4];
  $("date-field").hidden = !opening;
  $("edit-date").setAttribute("aria-expanded", String(opening));
  $("media-date").required = opening;
  if (opening) $("media-date").focus();
};
bindDismissal($("history"));
bindDismissal($("restart-confirm"));
let pendingStep = 0;
function cancelNavigation() {
  pendingStep = 0;
  unsaved.close();
}
bindDismissal(unsaved, cancelNavigation);
function hasUnsavedChanges() {
  return removedMixedTags.size > 0 || editorValues().some((value, i) => value !== originalValues[i]);
}
bindDismissal(editor, () => {
  if (editForm.inert) return;
  if (hasUnsavedChanges()) {
    unsaved.showModal();
    return;
  }
  editor.close();
});
$("discard-editor").onclick = () => editor.close();
$("keep-editing").onclick = cancelNavigation;
$("discard-unsaved").onclick = () => {
  const step = pendingStep;
  cancelNavigation();
  if (!step) return editor.close();
  action(() => moveEditor(step, true));
};
$("save-unsaved").onclick = () => {
  unsaved.close();
  editForm.requestSubmit();
  pendingStep = 0;
};
editor.addEventListener("close", () => {
  if (!editor.open) $("preview").replaceChildren();
});

function currentTag() {
  const start = tags.value.slice(0, tags.selectionStart).lastIndexOf(",") + 1;
  const comma = tags.value.indexOf(",", tags.selectionStart);
  const end = comma < 0 ? tags.value.length : comma;
  return { start, end, text: tags.value.slice(start, end).trim() };
}

function completeTag(value) {
  const { start, end } = currentTag();
  const after = tags.value.slice(end + 1).trimStart();
  const before = tags.value.slice(0, start) + (start ? " " : "");
  const prefix = before + value + ", ";
  tags.value = prefix + after;
  tags.setSelectionRange(prefix.length, prefix.length);
  updateTagList();
}

function enteredTags() {
  return tags.value.split(",").map((tag) => tag.trim()).filter(Boolean);
}

function updateTagList() {
  const selected = new Set(enteredTags().map((tag) => tag.toLowerCase()));
  const list = $("all-tags");
  const values = new Set([...page.tags, ...mixedTags, ...selected]);
  function showState(button) {
    const tag = button.value;
    const mixed = mixedTags.has(tag) && !removedMixedTags.has(tag) && !selected.has(tag);
    button.setAttribute("aria-pressed", mixed ? "mixed" : String(selected.has(tag)));
    button.title = mixed ? "On some items. Click to add to all selected items." : "";
  }
  // Keep existing buttons mounted while typing or toggling a tag.
  for (const button of Array.from(list.children)) {
    if (!values.delete(button.value)) button.remove();
    else showState(button);
  }
  for (const value of values) {
    const button = node("button", value, "chip");
    button.type = "button";
    button.value = value;
    showState(button);
    button.onclick = () => {
      const entries = enteredTags();
      const remaining = entries.filter((tag) => tag.toLowerCase() !== value);
      if (remaining.length === entries.length) {
        remaining.push(value);
        removedMixedTags.delete(value);
      } else if (mixedTags.has(value)) {
        removedMixedTags.add(value);
      }
      tags.value = remaining.length ? remaining.join(", ") + ", " : "";
      updateTagList();
    };
    list.append(button);
  }
  $("empty-tags").hidden = list.childElementCount > 0;
}

function labelCombobox(input, vocabulary, query, commit) {
  const list = $(input.getAttribute("aria-controls"));
  let active = -1;

  function hide() {
    active = -1;
    input.removeAttribute("aria-activedescendant");
    input.setAttribute("aria-expanded", "false");
    list.hidden = true;
    list.replaceChildren();
  }

  function position() {
    if (list.hidden) return;
    const field = input.getBoundingClientRect();
    const dialog = editor.getBoundingClientRect();
    const viewport = window.visualViewport;
    const top = viewport?.offsetTop ?? 0;
    const bottom = top + (viewport?.height ?? window.innerHeight);
    // Leave the tag buttons accessible while suggestions are open.
    const limit = Math.min(
      dialog.bottom,
      bottom,
      $("tag-bank").getBoundingClientRect().top,
    );
    const below = limit - field.bottom - 6;
    const above = field.top - Math.max(dialog.top, top) - 6;
    list.style.setProperty("--input-height", field.height + "px");
    list.style.maxHeight = "";
    const height = list.offsetHeight;
    const row = list.firstElementChild.offsetHeight;
    const flip = height > below && (above >= row || above > below);
    list.classList.toggle("above", flip);
    const room = Math.max(0, flip ? above : below);
    if (room < height) list.style.maxHeight = room + "px";
  }

  function accept(value) {
    hide();
    input.focus();
    if (value) commit(value);
  }

  function show() {
    hide();
    const search = query().toLowerCase();
    for (const value of vocabulary()) {
      if (!value.toLowerCase().includes(search)) continue;
      const option = node("div", value);
      option.id = list.id + "-" + list.childElementCount;
      option.setAttribute("role", "option");
      option.setAttribute("aria-selected", "false");
      option.onclick = () => accept(value);
      list.append(option);
    }
    if (!list.childElementCount) return;
    input.setAttribute("aria-expanded", "true");
    list.hidden = false;
    list.scrollTop = 0;
    position();
  }

  input.addEventListener("input", show);
  input.onclick = show;
  input.onblur = hide;
  editor.addEventListener("close", () => {
    if (!editor.open) hide();
  });
  editor.addEventListener("scroll", position);
  window.addEventListener("resize", position);
  window.visualViewport?.addEventListener("resize", position);
  window.visualViewport?.addEventListener("scroll", position);
  if (window.ResizeObserver) {
    const observer = new ResizeObserver(position);
    observer.observe(editor);
    observer.observe($("preview"));
  }
  // Keep the caret in the field until the option click completes.
  list.onmousedown = (event) => event.preventDefault();
  input.onkeydown = (event) => {
    if (event.isComposing) return;
    const { key } = event;
    const options = list.children;
    if (key === "Enter" || (key === "Tab" && !event.shiftKey && active >= 0)) {
      event.preventDefault();
      accept(options[active]?.textContent ?? query());
      return;
    }
    if (key === "Escape" && !list.hidden) {
      event.preventDefault();
      hide();
      return;
    }
    if (["ArrowLeft", "ArrowRight", "Home", "End"].includes(key)) hide();
    if (key !== "ArrowDown" && key !== "ArrowUp") return;
    if (list.hidden) show();
    if (!options.length) return;
    event.preventDefault();
    options[active]?.setAttribute("aria-selected", "false");
    if (key === "ArrowDown") active = (active + 1) % options.length;
    else active = active <= 0 ? options.length - 1 : active - 1;
    const option = options[active];
    option.setAttribute("aria-selected", "true");
    input.setAttribute("aria-activedescendant", option.id);
    option.scrollIntoView?.({ block: "nearest" });
  };
}

const category = $("category");
labelCombobox(category, () => page.categories, () => category.value.trim(), (value) => {
  category.value = value;
});
tags.addEventListener("input", updateTagList);
labelCombobox(tags, () => page.tags, () => currentTag().text, completeTag);
async function updateEditor(path, data, step = 0) {
  if (editForm.inert || editing.some(id => migratingIds.has(id))) return;
  $("item-error").textContent = "";
  editForm.inert = true;
  try {
    const origin = path === "edit" && editingSelection ? selectionOrigin() : null;
    const result = await api(path, origin && data.ids.length > 640
      ? { ...data, ids: undefined, ...selectionPayload(data.ids), confirmed: true } : data);
    if (origin) {
      selectionReturn = origin;
      deselectItems(data.ids);
    } else if (path === "edit") {
      for (const item of result.items || []) {
        if (selected.has(item.id)) selected.set(item.id, item);
      }
    }
    if (path === "review" && data.action.startsWith("rotate-")) {
      // Refresh the gallery without replacing the editor's draft or restarting playback.
      await load();
      const item = page.items.find((i) => i.id === data.id) ?? selected.get(data.id);
      if (item) $("preview").firstElementChild.dataset.rotation = item.rotation || 0;
      return;
    }
  } catch (error) {
    await showEditorError(error);
    return;
  } finally {
    editForm.inert = false;
    if ($("item-error").textContent) $("item-error").focus();
  }
  if (!step) editor.close();
  if (path === "review") {
    if (selected.delete(data.id)) saveSelection();
    message(data.action === "trash" ? "Moved to Trash." : "Restored from Trash.");
    await load();
    return;
  }
  if (path === "resolve") {
    message("");
    await status();
    return;
  }
  message("Changes saved locally. Items in Trash stay excluded from migration.");
  if (step) {
    originalValues = editorValues();
    await moveEditor(step);
  }
  await load();
}

editForm.addEventListener("submit", (e) => {
  e.preventDefault();
  if (editingSelection && !confirmChange("Save edits", editing.length)) return;
  action(() => updateEditor("edit", {
    ids: editing,
    bulk: editing.length > 1 ? bulkChanges() : undefined,
    title: $("media-details").hidden ? undefined : $("media-title").value,
    description: $("media-details").hidden ? undefined : $("media-description").value,
    date: $("media-date").value !== originalValues[4] && $("media-date").value
      ? new Date($("media-date").value).toISOString() : undefined,
    category: $("category").value,
    tags: enteredTags(),
  }, pendingStep));
});
for (const [button, keepLocal] of [
  ["keep-local", true],
  ["use-cloud", false],
])
  $(button).onclick = () =>
    action(() => updateEditor("resolve", { id: editing[0], keepLocal }));
const resumeDialog = $("resume-migration");
bindDismissal(resumeDialog);
$("resume-later").onclick = () => resumeDialog.close();

$("resume-paused").onclick = $("pending-migrations").onclick = () => action(offerMigrationResume);
async function offerMigrationResume() {
  if (!snapshotTarget || resumeDialog.open) return;
  const batches = await api("migrations/pending");
  $("pending-migrations").hidden = !batches.length;
  $("resume-paused").hidden = !batches.length || currentJob?.interruption !== "pause";
  if (!batches.length || resumeDialog.open || busy) return;
  $("resume-destination").textContent = $("destination").textContent;
  $("resume-error").textContent = "";
  const list = $("resume-batches");
  list.replaceChildren();
  for (const batch of batches) {
    const row = node("section");
    const details = node("details");
    const count = batch.count;
    const names = node("ul");
    names.append(...batch.items.map(item => node("li", item.name)));
    const summary = node("summary", count + (count === 1 ? " item remaining" : " items remaining"));
    const started = new Date(batch.started).toLocaleString();
    summary.append(node("span", "Started " + started, "muted"));
    details.append(summary, names);
    if (count > batch.items.length) {
      const previous = node("button", "Previous files", "secondary");
      const next = node("button", "Next files", "secondary");
      let offset = 0;
      previous.disabled = true;
      for (const control of [previous, next]) {
        control.onclick = async () => {
          previous.disabled = next.disabled = true;
          try {
            const start = offset + (control === next ? 100 : -100);
            const pages = await api("migrations/pending?offset=" + start);
            const page = pages.find(entry => entry.id === batch.id);
            if (page?.count !== count) throw new Error("Migration changed. Reopen the remaining queue.");
            offset = start;
            names.replaceChildren(...page.items.map(item => node("li", item.name)));
            names.scrollTop = 0;
          } catch (error) {
            $("resume-error").textContent = error.message;
          } finally {
            previous.disabled = offset === 0;
            next.disabled = offset + 100 >= count;
          }
        };
      }
      details.append(previous, next);
    }
    const button = node("button", "Resume migration");
    if (batches.length > 1) button.setAttribute("aria-label", "Resume migration started " + started);
    button.type = "button";
    button.onclick = async () => {
      const enabled = list.querySelectorAll("button:not(:disabled)");
      for (const control of enabled) control.disabled = true;
      $("resume-error").textContent = "";
      try {
        await api("migrate", { resume: batch.id });
      } catch (error) {
        $("resume-error").textContent = error.message;
        for (const control of enabled) control.disabled = false;
        return;
      }
      resumeDialog.close();
      await action(status);
    };
    const discard = node("button", "Discard remaining queue", "secondary");
    discard.onclick = async () => {
      if (!window.confirm("Discard " + count.toLocaleString() + " queued items? Completed uploads stay in place.")) return;
      try {
        await api("migrations/discard", { batch: batch.id });
        row.remove();
        if (!list.children.length) {
          resumeDialog.close();
          $("pending-migrations").hidden = $("resume-paused").hidden = true;
        }
      } catch (error) {
        $("resume-error").textContent = error.message;
      }
    };
    row.append(details, button, discard);
    list.append(row);
  }
  resumeDialog.showModal();
}

$("poll").onchange = schedule;
action(async () => {
  try {
    await status();
    await action(loadStorage);
    await load();
    if (!busy) await action(offerMigrationResume);
  } catch (error) {
    galleryStatus("Could not open library");
    throw error;
  } finally {
    schedule();
  }
});

let credentialRequest = 0;
function resetCredentialStatus(connected) {
  credentialRequest++;
  $("check-credentials").disabled = false;
  $("credential-status").className = "";
  $("credential-status").textContent = connected
    ? "Check the AWS sign-in used by this workspace."
    : "Setup uses the default AWS profile on this computer.";
}
$("storage-region").onchange = () => resetCredentialStatus(false);
$("check-credentials").onclick = async () => {
  const request = ++credentialRequest;
  const button = $("check-credentials");
  const status = $("credential-status");
  button.disabled = true;
  status.className = "";
  status.textContent = "Checking your AWS sign-in…";
  try {
    const region = snapshotTarget?.region || $("storage-region").value;
    const result = await api("storage/credentials?region=" + encodeURIComponent(region));
    if (request !== credentialRequest) return;
    status.replaceChildren(`Valid ${result.profile} · AWS account `, copyValue("AWS account ID", result.account),
      node("br"), "Resource permissions are checked separately.");
    status.className = "verified";
    await action(offerMigrationResume);
  } catch (error) {
    if (request !== credentialRequest) return;
    status.textContent = error.message;
    status.className = "error";
  } finally {
    if (request === credentialRequest) button.disabled = false;
  }
};

let storageProposal;
let snapshotTarget;
let snapshotProposal;
let gallerySettings;
function renderGalleryConfig() {
  if (!gallerySettings) return;
  const input = $("gallery-origin").value.trim();
  let origin;
  try {
    const url = new URL(input);
    if (url.protocol === "https:" && input.replace(/\/$/, "") === url.origin) origin = url.origin;
  } catch {
    // Keep the catalog fields visible while the user edits an incomplete URL.
  }
  const { bucket, table, prefix, library, catalogId, generation } = gallerySettings;
  const api = { bucket, table, prefix, library, catalogId, generation, origins: origin ? [origin] : [], verifiers: {} };
  $("gallery-values").replaceChildren();
  for (const [key, value] of Object.entries(api)) {
    const field = node("dd");
    if (key === "origins" && !origin) field.textContent = "Check the website origin below";
    else field.append(copyValue(key, typeof value === "string" ? value : JSON.stringify(value)));
    const row = node("div");
    row.append(node("dt", key), field);
    $("gallery-values").append(row);
  }
  $("gallery-validation").textContent = !input || origin ? "" : "Enter an HTTPS origin without a path, credentials, query or fragment.";
  $("gallery-export").hidden = !origin;
  $("gallery-json").value = origin ? JSON.stringify({ api }, null, 2) : "";
  $("gallery-output").hidden = false;
}
async function loadGalleryConfig() {
  const refresh = $("load-gallery-config");
  if (refresh.disabled) return;
  refresh.disabled = true;
  gallerySettings = null;
  $("gallery-output").hidden = true;
  $("gallery-json").value = "";
  $("gallery-values").replaceChildren();
  $("gallery-feedback").textContent = "Checking the connected catalog…";
  try {
    gallerySettings = await api("storage/gallery");
    renderGalleryConfig();
    $("gallery-feedback").textContent = "";
  } catch (error) {
    $("gallery-feedback").textContent = error.message;
  } finally {
    refresh.disabled = false;
  }
}
$("gallery-origin").oninput = renderGalleryConfig;
for (const id of ["preview-reload","load-gallery-config"]) $(id).append(actionIcon("M21 4v6h-6 M3 20v-6h6 M20 10a8.5 8.5 0 0 0-15-4 M4 14a8.5 8.5 0 0 0 15 4"));
$("load-gallery-config").onclick = loadGalleryConfig;
$("storage-disclosure").ontoggle = () => {
  if ($("storage-disclosure").open && !$("gallery-setup").hidden) loadGalleryConfig();
};
attachCopy($("gallery-json"), "gallery JSON", $("copy-gallery-config"));

const snapshotDialog = $("snapshot-confirm");
bindDismissal(snapshotDialog);
$("snapshot-cancel").onclick = () => snapshotDialog.close();
$("snapshot-tier").onchange = () => {
  const warm = $("snapshot-tier").value !== "cold";
  $("snapshot-cold").disabled = warm;
  $("cold-options").hidden = warm;
  $("cold-help").hidden = warm;
};
function reviewSnapshot(settings, description, action, pricing) {
  snapshotProposal = { ...snapshotTarget, ...settings };
  $("snapshot-review").textContent = `Table ${snapshotProposal.table} in ${snapshotProposal.region}. ${description}`;
  if (settings.name) $("snapshot-review").append(node("br"), "Snapshot name ", copyValue("snapshot name", settings.name));
  $("snapshot-apply").hidden = !action;
  $("snapshot-cancel").textContent = action ? "Cancel" : "Close";
  $("snapshot-apply").textContent = action;
  $("snapshot-pricing").href = pricing;
  $("snapshot-feedback").textContent = "";
  snapshotDialog.showModal();
}
$("manual-snapshot").onsubmit = (event) => {
  event.preventDefault();
  const name = $("snapshot-name").value.trim() ||
    "photo-copy-" + new Date().toISOString().replace(/[:.]/g, "-");
  reviewSnapshot({ kind: "manual", name },
    `Create a snapshot now and retain it until manually deleted.`,
    "Create snapshot", "https://aws.amazon.com/dynamodb/pricing/");
};
let backupRole;
let roleRequest = 0;
function selectedRole() {
  return $("snapshot-role").value.trim();
}
function resetRole() {
  roleRequest++;
  $("setup-role").hidden = true;
  backupRole = null;
  $("lookup-role").disabled = false;
  $("review-monthly").disabled = false;
  $("role-status").className = "note";
  $("role-status").textContent = "The role will be checked before review.";
}
async function lookupBackupRole() {
  resetRole();
  const request = roleRequest;
  const name = selectedRole();
  const status = $("role-status");
  if (name.startsWith("arn:")) {
    backupRole = { name, arn: name };
    status.textContent = "Using the role ARN you entered.";
    return;
  }
  $("lookup-role").disabled = true;
  $("review-monthly").disabled = true;
  status.textContent = "Looking up the backup role…";
  try {
    const result = await api("storage/backup-role?name=" + encodeURIComponent(name));
    if (request !== roleRequest) return;
    showBackupRole(result, "Found ");
  } catch (error) {
    if (request !== roleRequest) return;
    status.textContent = error.message;
    status.className = "note error";
    if (error.status === 404 && (!name || name === "AWSBackupDefaultServiceRole")) {
      status.textContent = "This account has no default AWS Backup role.";
      status.className = "note";
      $("setup-role").hidden = false;
    } else {
      $("role-options").open = true;
    }
  } finally {
    if (request === roleRequest) {
      $("lookup-role").disabled = false;
      $("review-monthly").disabled = false;
    }
  }
}
function showBackupRole(result, prefix) {
  backupRole = result;
  const status = $("role-status");
  status.replaceChildren(prefix, copyValue("role name", result.name), node("br"),
    copyValue("role ARN", result.arn));
  status.className = "note verified";
}
const roleDialog = $("role-confirm");
bindDismissal(roleDialog);
$("role-cancel").onclick = () => roleDialog.close();
$("setup-role").onclick = async () => {
  const request = roleRequest;
  $("setup-role").disabled = true;
  try {
    const { account } = await api("storage/credentials");
    if (request !== roleRequest || !$("monthly-settings").open) return;
    $("role-account").textContent = account;
    roleDialog.showModal();
  } catch (error) {
    if (request === roleRequest) $("role-status").textContent = error.message;
  } finally {
    $("setup-role").disabled = false;
  }
};
$("role-create").onclick = async () => {
  if (!roleDialog.open) return;
  roleDialog.close();
  resetRole();
  const controls = ["snapshot-role", "lookup-role", "review-monthly"];
  for (const id of controls) $(id).disabled = true;
  $("role-status").textContent = "Creating the default role and attaching both policies…";
  try {
    const result = await api("storage/backup-role", {
      account: $("role-account").textContent, confirmed: true,
    });
    $("role-setup-warning").hidden = true;
    showBackupRole(result, "Created ");
  } catch (error) {
    $("role-status").className = "note error";
    $("role-status").textContent = error.message;
    $("role-setup-warning").hidden = false;
  } finally {
    for (const id of controls) $(id).disabled = false;
  }
};
$("snapshot-role").oninput = resetRole;
$("lookup-role").onclick = lookupBackupRole;
$("monthly-settings").ontoggle = () => {
  if ($("monthly-settings").open && !backupRole && !$("lookup-role").disabled) lookupBackupRole();
};
$("monthly-snapshot").onsubmit = async (event) => {
  event.preventDefault();
  if (!backupRole) {
    await lookupBackupRole();
    if (!backupRole || !$("monthly-settings").open) return;
  }
  const day = $("snapshot-day").valueAsNumber;
  const retain = $("snapshot-retain").valueAsNumber;
  const coldAfter = $("snapshot-cold").disabled ? 0 : $("snapshot-cold").valueAsNumber;
  if (coldAfter && retain < coldAfter + 90) {
    $("snapshot-feedback").textContent = "Keep each backup for at least 90 days after the cold storage transition.";
    return;
  }
  const vault = $("snapshot-vault").value.trim();
  const role = backupRole.arn;
  const proposal = { ...snapshotTarget, kind: "monthly", day, retain, coldAfter, vault, role };
  $("review-monthly").disabled = true;
  $("snapshot-feedback").textContent = "Checking AWS Backup…";
  try {
    const review = await api("storage/snapshot", { ...proposal, review: true });
    if (!$("monthly-settings").open || snapshotDialog.open) {
      $("snapshot-feedback").textContent = "";
      return;
    }
    showSchedule(proposal, review);
  } catch (error) {
    $("snapshot-feedback").textContent = error.message;
  } finally {
    $("review-monthly").disabled = false;
  }
};
function showSchedule(proposal, { current, revision, id }) {
  const fields = [
    ["day", "Monthly start", day => `Day ${day} at 05:00 UTC`],
    ["retain", "Retention", days => `${days} days`],
    ["coldAfter", "Storage", days => days ? `Move to cold storage after ${days} days` : "Warm only"],
    ["vault", "Backup vault", (value, side) => copyValue(side + " vault", value)],
    ["role", "Role ARN", (value, side) => value ? copyValue(side + " role ARN", value) : "Table not assigned"],
  ];
  const changes = current && fields.filter(([key]) => current[key] !== proposal[key]);
  const action = !current ? "Create monthly plan" : changes.length ? "Apply changes" : "";
  const summary = !current ? "No Photo Copy schedule exists for this table." :
    !changes.length ? "The schedule already matches. No changes needed." :
    changes.length === 1 ? "1 setting will change." : `${changes.length} settings will change.`;
  reviewSnapshot({ ...proposal, revision }, summary, action, "https://aws.amazon.com/backup/pricing/");
  const review = $("snapshot-review");
  if (id) review.append(node("br"), "Plan ID ", copyValue("Plan ID", id));
  const table = node("table");
  const header = node("tr");
  header.append(node("th", "Setting"), node("th", "Current"), node("th", "Proposed"));
  table.append(header);
  for (const [key, label, format] of fields) {
    const row = node("tr");
    const before = node("td");
    const after = node("td");
    before.append(current ? format(current[key], "current") : "—");
    after.append(format(proposal[key], "proposed"));
    if (current && current[key] !== proposal[key]) {
      after.className = "changed";
      after.prepend(node("strong", "Changed"), node("br"));
    }
    row.append(node("th", label), before, after);
    table.append(row);
  }
  review.append(table);
  if (current && !current.role) review.append("Applying assigns this table to the existing plan.");
  if (current?.role && current.role !== proposal.role) review.append("Applying replaces the table assignment with one using the proposed role.");
}
$("snapshot-apply").onclick = async () => {
  const request = snapshotProposal;
  snapshotProposal = null;
  snapshotDialog.close();
  const buttons = document.querySelectorAll("#manual-snapshot button, #review-monthly");
  for (const button of buttons) button.disabled = true;
  $("snapshot-feedback").textContent = "Submitting backup request…";
  try {
    const result = await api("storage/snapshot", { ...request, confirmed: true });
    const label = request.kind === "manual" ? "Snapshot ARN" : "Plan ID";
    $("snapshot-feedback").replaceChildren(result.message, node("br"), label + " ",
      copyValue(label, result.identifier));
  } catch (error) {
    $("snapshot-feedback").textContent = error.message;
  } finally {
    for (const button of buttons) button.disabled = false;
  }
};
async function loadStorage() {
  const setup = await api("storage");
  $("storage-panel").hidden = !setup.enabled;
  if (!setup.enabled) return;
  $("bucket-requirements").replaceChildren(
    ...setup.requirements.map((text) => node("li", text)),
  );
  const region = setup.options.Region || "";
  if (region && !Array.from($("storage-region").options).some(option => option.value === region)) {
    $("storage-region").add(new Option(region, region));
  }
  $("storage-region").value = region;
  $("storage-table").value = setup.options.Table || "";
  if (setup.options.Table) {
    $("catalog-version").value = String(setup.options.CatalogVersion || 1);
    $("catalog-version").disabled = true;
  }
  $("storage-name").value = setup.options.Bucket || "";
}
function storageFeedback(text, error = false) {
  $("storage-feedback").textContent = text;
  $("storage-feedback").classList.toggle("error", error);
}
$("storage-backups").onchange = () => {
  $("storage-backup-days").disabled = $("storage-backups").value !== "enable";
};
let backupTarget;
function showBackups(result) {
  const { backups } = result;
  backupTarget = result;
  const windowText = backups.days ? ` (recovery window of ${backups.days} days)` : "";
  $("backup-status").textContent = `${result.table} · Point-in-time recovery ` +
    (backups.enabled ? `enabled${windowText}.` : "disabled.");
  $("enable-backups").hidden = backups.enabled;
}
async function backupRequest(body) {
  $("check-backups").disabled = true;
  $("confirm-backups").disabled = true;
  $("enable-backups").hidden = true;
  $("backup-status").textContent = body ? "Enabling and verifying backups…" : "Checking backups…";
  try {
    showBackups(await api("storage/backups", body));
  } catch (error) {
    $("backup-status").textContent = error.message;
  } finally {
    $("check-backups").disabled = false;
    $("confirm-backups").disabled = false;
  }
}
$("check-backups").onclick = () => backupRequest();
$("backup-form").onsubmit = (event) => {
  event.preventDefault();
  if (!backupTarget || backupTarget.backups.enabled) return;
  const { table, region } = backupTarget;
  return backupRequest({ table, region, days: $("backup-days").valueAsNumber, confirmed: true });
};
let bucketMode = "existing";
let existingBucketName = "";
let createBucketPrefix = "photo-copy-media";
$("bucket-source").onchange = () => {
  if (bucketMode === "existing") existingBucketName = $("storage-name").value;
  else createBucketPrefix = $("storage-name").value;
  bucketMode = $("bucket-source").value;
  const create = bucketMode === "create";
  $("bucket-name-label").textContent = create
    ? "New bucket name prefix"
    : "Existing bucket name";
  $("storage-name").placeholder = create
    ? "photo-copy-media"
    : "my-private-media-bucket";
  $("storage-name").value = create ? createBucketPrefix : existingBucketName;
};
$("storage-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  $("review-storage").disabled = true;
  try {
    storageFeedback(
      "Identifying the default AWS profile and preparing a proposal…",
    );
    const plan = await api("storage/plan", {
      backupDays: $("storage-backup-days").disabled ? 0 : $("storage-backup-days").valueAsNumber,
      catalogVersion: Number($("catalog-version").value),
      createTable: $("table-source").value === "create",
      create: $("bucket-source").value === "create",
      name: $("storage-name").value,
      region: $("storage-region").value,
      table: $("storage-table").value,
    });
    storageProposal = plan;
    $("storage-proposal").replaceChildren(
      "AWS account (default profile) ", copyValue("AWS account ID", plan.bucket.account),
      node("br"), "AWS region ", copyValue("AWS region", plan.bucket.region),
      node("br"), plan.create ? "Create and configure bucket " : "Check and use bucket ",
      copyValue("bucket name", plan.bucket.name),
      node("br"), plan.createTable ? "Create on-demand catalog table " : "Use existing catalog table ",
      copyValue("table name", plan.table), node("br"),
      `Migration format: ${plan.catalogVersion === 2 ? "v2 for s3-photo-gallery (WebP previews)" : "v1 legacy"}.`,
    );
    $("storage-backup-review").textContent = plan.backupDays
      ? `Enable paid DynamoDB point-in-time recovery for ${plan.table} with a recovery window of ${plan.backupDays} days if disabled. Existing recovery settings will be preserved. S3 media is separate.`
      : "No backup changes requested.";
    $("storage-cost").textContent = plan.cost;
    $("storage-access").textContent = plan.accessNotice;
    $("gallery-recommendation").hidden = plan.catalogVersion !== 2;
    $("storage-policy").textContent = JSON.stringify(
      JSON.parse(plan.httpsPolicy),
      null,
      2,
    );
    $("apply-storage").textContent = (plan.create || plan.createTable)
      ? "Create & configure storage"
      : "Check & use existing bucket";
    $("storage-confirm-error").textContent = "";
    $("storage-confirm").showModal();
    storageFeedback(
      "Review the proposal before confirming. No resources have been created yet.",
    );
  } catch (error) {
    storageFeedback(error.message, true);
  } finally {
    $("review-storage").disabled = busy;
  }
});
function cancelStorage() {
  if ($("apply-storage").disabled) return;
  $("storage-confirm").close();
  storageProposal = null;
  storageFeedback("Storage setup canceled. No resources were created.");
}
bindDismissal($("storage-confirm"), cancelStorage);
$("cancel-storage").onclick = cancelStorage;
$("apply-storage").onclick = async () => {
  if (!storageProposal) return;
  $("apply-storage").disabled = true;
  try {
    await api("storage/apply", { id: storageProposal.id, confirmed: true });
    $("storage-confirm").close();
    storageProposal = null;
    storageFeedback(
      "Storage setup started. Follow Activity for completion or recovery instructions.",
    );
    await status();
  } catch (error) {
    $("storage-confirm-error").textContent = error.message;
  } finally {
    $("apply-storage").disabled = false;
  }
};

const cleanup = $("cleanup-confirm");
function cancelCleanup() {
  if (!disconnecting) cleanup.close();
}
bindDismissal(cleanup, cancelCleanup);
$("cancel-cleanup").onclick = cancelCleanup;
$("cleanup").onclick = () => {
  cleanup.dataset.workspace = $("cleanup").dataset.workspace;
  $("cleanup-path").replaceChildren(copyValue("workspace path", cleanup.dataset.workspace));
  $("cleanup-error").textContent = busy ? "Wait for active work to finish before disconnecting." : "";
  cleanup.showModal();
};
$("confirm-cleanup").onclick = async () => {
  disconnecting = true;
  clearTimeout(timer);
  for (const button of cleanup.querySelectorAll("button")) button.disabled = true;
  try {
    await api("disconnect", { confirmed: true, workspace: cleanup.dataset.workspace });
  } catch (error) {
    disconnecting = false;
    for (const button of cleanup.querySelectorAll("button")) button.disabled = false;
    $("cleanup-error").textContent = error.message;
    schedule();
    return;
  }
  ++statusRequest;
  cleanup.close();
  document.body.replaceChildren($("cleanup-complete").content);
  $("released-path").append(copyValue("workspace path", cleanup.dataset.workspace));
  document.querySelector("h1").focus();
};

$("restart-app").onclick = () => $("restart-confirm").showModal();
$("cancel-restart").onclick = () => $("restart-confirm").close();
$("confirm-restart").onclick = async () => {
  $("restart-confirm").close();
  $("restart-app").disabled = true;
  try {
    const previous = await api("restart", { confirmed: true });
    $("restart-feedback").textContent = "Restarting… waiting for the app to reconnect.";
    const deadline = Date.now() + 120000;
    const reconnect = async () => {
      try {
        const current = await api("instance");
        if (current.instance !== previous.instance) { window.location.reload(); return; }
      } catch { /* The listener is unavailable while the process restarts. */ }
      if (Date.now() < deadline) { setTimeout(reconnect, 1000); return; }
      $("restart-feedback").textContent = "The app has not reconnected. Check the terminal and launch it again if needed.";
      $("restart-app").disabled = false;
    };
    setTimeout(reconnect, 1000);
  } catch (error) {
    $("restart-feedback").textContent = error.message;
    $("restart-app").disabled = false;
  }
};
