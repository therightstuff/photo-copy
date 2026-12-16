"use strict";
const $ = (id) => document.getElementById(id);
let page = { items: [], offset: 0, limit: 40, matched: 0 };
let selected = new Set();
let editing = [];
let lastFinishedJob = "";
let timer;
let busy = false;
let sourceSignature = "";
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
  if (!response.ok) throw new Error(await response.text());
  return response.json();
}
function message(text, error = false) {
  if (error && $("editor").open) $("item-error").textContent = text;
  $("message").textContent = text;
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
function selectionState() {
  $("selected").textContent = selected.size + " selected";
  $("labels").disabled = busy || !selected.size;
  $("migrate").disabled = busy || !selected.size || !$("refresh").dataset.cloud;
  $("select-page").checked =
    page.items.length > 0 && page.items.every((i) => selected.has(i.id));
}
async function load(offset = page.offset) {
  const query = new URLSearchParams(new FormData($("filters")));
  query.set("offset", offset);
  page = await api("items?" + query);
  for (const id of ["total", "migrated", "dirty"]) $(id).textContent = page[id];
  $("pending").textContent = page.total - page.migrated;
  choices("known-tags", page.tags);
  choices("known-categories", page.categories);
  const cards = page.items.map((item) => {
    const card = node("article", undefined, "card");
    const top = node("div", undefined, "card-top");
    const label = node("label", undefined, "check");
    const check = node("input");
    check.type = "checkbox";
    check.checked = selected.has(item.id);
    check.setAttribute("aria-label", "Select " + item.name);
    check.addEventListener("change", () => {
      if (check.checked) selected.add(item.id);
      else selected.delete(item.id);
      selectionState();
    });
    label.append(
      check,
      node(
        "span",
        item.migrated ? "Migrated" : "Not migrated",
        item.migrated ? "badge migrated" : "badge",
      ),
    );
    top.append(label);
    if (item.dirty) top.append(node("span", "Labels pending", "muted"));
    const name = node("button", item.name, "media-name");
    name.addEventListener("click", () => edit([item.id]));
    card.append(
      top,
      ...(/\.(jpe?g|png|tiff?|gif|heic|webp)$/i.test(item.name)
        ? [thumbnail(item)]
        : []),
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
    card.append(chips);
    if (item.error) card.append(node("p", item.error, "error"));
    return card;
  });
  $("cards").replaceChildren(...cards);
  if (!cards.length)
    $("cards").append(
      node(
        "p",
        page.total
          ? "No media matches these filters."
          : "Your library is empty. Import Takeout ZIPs to get started.",
      ),
    );
  for (const suffix of ["", "-top"]) {
    $("page" + suffix).textContent = page.matched
      ? `${page.offset + 1}–${Math.min(page.offset + page.limit, page.matched)} of ${page.matched}`
      : "0 results";
    $("previous" + suffix).disabled = !page.offset;
    $("next" + suffix).disabled = page.offset + page.limit >= page.matched;
  }
  selectionState();
}
function thumbnail(item) {
  const button = node("button", undefined, "thumbnail");
  button.type = "button";
  button.setAttribute("aria-label", "Preview " + item.name);
  button.addEventListener("click", () => edit([item.id]));
  const image = node("img");
  image.alt = "";
  image.setAttribute("loading", "lazy");
  image.setAttribute("decoding", "async");
  image.addEventListener("error", () => {
    button.replaceChildren(node("span", "Preview unavailable"));
  }, { once: true });
  image.src = "/api/media/" + item.id;
  button.append(image);
  return button;
}
function edit(ids) {
  editing = ids;
  const item =
    ids.length === 1 ? page.items.find((i) => i.id === ids[0]) : null;
  $("edit-title").textContent = item
    ? item.name
    : `Edit ${ids.length} selected items`;
  $("category").value = item?.category || "";
  $("tags").value = item?.tags?.join(", ") || "";
  $("all-tags").replaceChildren();
  updateTagList();
  $("details").textContent = item
    ? `SHA-256: ${item.id}`
    : "These labels will replace the labels on every selected item.";
  $("item-error").textContent = item?.error || "";
  $("preview").replaceChildren();
  if (item) {
    const isVideo = /\.(mp4|mov|avi|mkv)$/i.test(item.name);
    const preview = node(isVideo ? "video" : "img");
    if (isVideo) {
      preview.controls = true;
      preview.preload = "none";
    } else {
      preview.alt = item.name;
      preview.loading = "lazy";
    }
    preview.src = "/api/media/" + item.id;
    $("preview").append(preview);
  }
  $("keep-local").hidden = !item?.conflict;
  $("use-cloud").hidden = $("keep-local").hidden;
  $("editor").showModal();
}
async function status() {
  const s = await api("status");
  await loadSources(s.takeoutDirectory);
  busy = s.job.running;
  $("review-storage").disabled = busy;
  $("storage-binding").textContent = s.cloud
    ? "This workspace is bound to its current bucket and catalog. Start with a separate workspace to select a different destination."
    : "This local workspace can be connected to S3 and DynamoDB here without restarting.";
  $("destination").textContent = s.cloud
    ? `${s.library} · ${s.bucket} / ${s.table}`
    : s.library + " · Offline organization";
  $("refresh").dataset.cloud = s.cloud ? "yes" : "";
  $("refresh").disabled = busy || !s.cloud;
  $("import-selected").disabled = busy || !savedSources.active;
  $("save-source").disabled = busy;
  $("takeout-source").disabled = busy;
  $("job").textContent = s.job.kind
    ? `${s.job.kind}: ${busy ? "running" : "finished"} · ${s.job.done}/${s.job.total}`
    : "Ready. Import an export or refresh your cloud catalog.";
  $("progress").max = Math.max(1, s.job.total);
  if (busy && !s.job.total) $("progress").removeAttribute("value");
  else $("progress").value = s.job.done;
  if (s.job.error) message(s.job.error, true);
  if (!busy && s.job.id && s.job.id !== lastFinishedJob) {
    lastFinishedJob = s.job.id;
    await load();
  }
  selectionState();
}
function schedule() {
  clearTimeout(timer);
  const delay = Number($("poll").value);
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
  $("source-path").textContent =
    current?.path || "No source selected. Save an export directory below.";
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
    selected.clear();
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
      selected.clear();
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
$("import-selected").onclick = () =>
  action(async () => {
    message("Starting import…");
    await api("import", {});
    message("Import started. Original ZIPs are retained.");
    await status();
  });
$("filters").addEventListener("submit", (e) => {
  e.preventDefault();
  selected.clear();
  action(() => load(0));
});
$("reload").onclick = () =>
  action(async () => {
    await status();
    await load();
  });
$("refresh").onclick = () =>
  action(async () => {
    message("Starting cloud refresh…");
    await api("refresh", {});
    message(
      "Cloud refresh started; indexed objects will be read and verified.",
    );
    await status();
  });
for (const suffix of ["", "-top"]) {
  $("previous" + suffix).onclick = () =>
    action(() => load(Math.max(0, page.offset - page.limit)));
  $("next" + suffix).onclick = () => action(() => load(page.offset + page.limit));
}
$("select-page").onchange = (e) => {
  for (const i of page.items) {
    if (e.target.checked) selected.add(i.id);
    else selected.delete(i.id);
  }
  action(() => load());
};
$("labels").onclick = () => edit([...selected]);
$("migrate").onclick = () =>
  action(async () => {
    message("Starting migration…");
    await api("migrate", { ids: [...selected] });
    message(`Migration started for ${selected.size} items.`);
    await status();
  });
$("close-editor").onclick = () => $("editor").close();
$("editor").addEventListener("close", () => {
  if ($("editor").open) return;
  $("preview").replaceChildren();
});
const tags = $("tags");
const editor = $("editor");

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
  const values = new Set([...page.tags, ...selected]);
  // Keep existing buttons mounted while typing or toggling a tag.
  for (const button of Array.from(list.children)) {
    if (!values.delete(button.value)) button.remove();
    else button.setAttribute("aria-pressed", String(selected.has(button.value)));
  }
  for (const value of values) {
    const button = node("button", value, "chip");
    button.type = "button";
    button.value = value;
    button.setAttribute("aria-pressed", String(selected.has(value)));
    button.onclick = () => {
      const entries = enteredTags();
      const remaining = entries.filter((tag) => tag.toLowerCase() !== value);
      if (remaining.length === entries.length) remaining.push(value);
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
$("edit-form").addEventListener("submit", (e) => {
  e.preventDefault();
  action(async () => {
    await api("edit", {
      ids: editing,
      category: $("category").value,
      tags: enteredTags(),
    });
    $("editor").close();
    message(
      "Labels saved locally. Migrate the selection to sync them to DynamoDB.",
    );
    await load();
  });
});
for (const [button, keepLocal] of [
  ["keep-local", true],
  ["use-cloud", false],
])
  $(button).onclick = () =>
    action(async () => {
      await api("resolve", { id: editing[0], keepLocal });
      $("editor").close();
      message("Resolving metadata conflict.");
      await status();
    });
$("poll").onchange = schedule;
action(async () => {
  await status();
  await loadStorage();
  await load(0);
  schedule();
});

let storageProposal;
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
  $("storage-name").value = setup.options.Bucket || "";
}
function storageFeedback(text, error = false) {
  $("storage-feedback").textContent = text;
  $("storage-feedback").classList.toggle("error", error);
}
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
      createTable: $("table-source").value === "create",
      create: $("bucket-source").value === "create",
      name: $("storage-name").value,
      region: $("storage-region").value,
      table: $("storage-table").value,
    });
    storageProposal = plan;
    $("storage-proposal").textContent =
      `${plan.create ? "Create and configure" : "Check and use"} bucket ${plan.bucket.name} in ${plan.bucket.region}, AWS account ${plan.bucket.account}, using profile default. ${plan.createTable ? "Create on-demand catalog table" : "Use existing catalog table"}: ${plan.table}.`;
    $("storage-cost").textContent = plan.cost;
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
$("cancel-storage").onclick = () => {
  $("storage-confirm").close();
  storageProposal = null;
  storageFeedback("Storage setup canceled. No resources were created.");
};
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

$("storage-confirm").addEventListener("cancel", () => {
  storageProposal = null;
  storageFeedback("Storage setup canceled. No resources were created.");
});

$("restart-app").onclick = async () => {
  if (!window.confirm("Restart Photo Copy? Active work will be canceled; completed progress is saved. Pending items can be retried after restart.")) return;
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
