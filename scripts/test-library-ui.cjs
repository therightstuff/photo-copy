// Optional DOM integration check. See CONTRIBUTING.md for the isolated jsdom setup.
"use strict";
const assert = require("node:assert/strict");
const { spawn, execFileSync } = require("node:child_process");
const { mkdtempSync, rmSync, readFileSync, existsSync } = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const { once } = require("node:events");
const { JSDOM, CookieJar, VirtualConsole } = require("jsdom");
const usage =
  "Usage: node scripts/test-library-ui.cjs [--] BINARY\n\nExercise the local UI with synthetic data using an executable built in the devcontainer.\nOptions: -h, --help  Show this help and exit.";
const args = process.argv.slice(2);
const endOptions = args[0] === "--";
if (endOptions) args.shift();
const help =
  !endOptions &&
  args.length === 1 &&
  (args[0] === "--help" || args[0] === "-h");
const binary = args[0];
const gallery = process.env.PHOTO_COPY_TEST_GALLERY === "1";
let root;
let child;
let mockChild;
let dom;
async function until(predicate, description) {
  const deadline = Date.now() + 15000;
  while (!(await predicate())) {
    if (Date.now() > deadline) throw new Error("Timed out: " + description);
    await new Promise((resolve) => setTimeout(resolve, 25));
  }
}
(async () => {
  if (help) {
    console.log(usage);
    return;
  }
  if (args.length !== 1 || (!endOptions && binary.startsWith("-"))) {
    console.error(usage);
    process.exitCode = 2;
    return;
  }
  root = mkdtempSync(path.join(os.tmpdir(), "photo-copy-ui-"));
  try {
    mockChild = spawn(
      "python3",
      [path.join(__dirname, "mock_aws.py"), path.join(root, "mock-aws"), ...(gallery ? ["--gallery"] : [])],
      { stdio: ["ignore", "pipe", "inherit"] },
    );
    const mock = await new Promise((resolve, reject) => {
      let output = "";
      const timeout = setTimeout(
        () => reject(new Error("Mock AWS did not start")),
        15000,
      );
      mockChild.on("error", (error) => {
        clearTimeout(timeout);
        reject(error);
      });
      mockChild.stdout.on("data", (chunk) => {
        output += chunk;
        if (output.includes("\n")) {
          clearTimeout(timeout);
          try {
            resolve(JSON.parse(output.trim()));
          } catch (error) {
            reject(error);
          }
        }
      });
    });
    execFileSync("python3", [
      "-c",
      `import base64,pathlib,sys,zipfile
root=pathlib.Path(sys.argv[1]);takeout=root/'takeout';takeout.mkdir()
with zipfile.ZipFile(takeout/'takeout.zip','w') as z:
 z.writestr('Takeout/Google Photos/Album/photo.png',base64.b64decode('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a6R0AAAAASUVORK5CYII='))
 z.writestr('Takeout/Google Photos/Album/photo.png.json','invalid metadata JSON')`,
      root,
    ]);
    child = spawn(binary, ["serve", "--web", "--port", "0"], {
      stdio: ["ignore", "pipe", "pipe"],
      env: {
        ...process.env,
        PHOTO_COPY_CONFIG_DIR: path.join(root, "config"),
        ...mock.env,
      },
    });
    let stderr = "";
    child.stderr.on("data", (chunk) => {
      stderr += chunk;
    });
    const launch = await new Promise((resolve, reject) => {
      let stdout = "";
      const timeout = setTimeout(
        () => reject(new Error("Server launch URL not received: " + stderr)),
        15000,
      );
      child.on("error", reject);
      child.on("exit", (code) =>
        reject(new Error("Server exited: " + code + " " + stderr)),
      );
      child.stdout.on("data", (chunk) => {
        stdout += chunk;
        const match = stdout.match(
          /http:\/\/127\.0\.0\.1:\d+\/setup\.html/,
        );
        if (match) {
          clearTimeout(timeout);
          resolve(match[0]);
        }
      });
    });
    const jar = new CookieJar();
    const errors = [];
    const virtualConsole = new VirtualConsole();
    let setupNavigation = 0;
    virtualConsole.on("jsdomError", (error) => {
      if (
        error.message.includes("Not implemented: navigation") &&
        setupNavigation === 0
      )
        setupNavigation++;
      else errors.push(error.message);
    });
    const domOptions = {
      cookieJar: jar,
      resources: "usable",
      runScripts: "dangerously",
      pretendToBeVisual: true,
      virtualConsole,
      beforeParse(window) {
        window.IntersectionObserver = class { observe() {} disconnect() {} unobserve() {} };
        window.HTMLDialogElement.prototype.showModal = function () {
          this.open = true;
        };
        window.HTMLDialogElement.prototype.close = function () {
          this.open = false;
          this.dispatchEvent(new window.Event("close"));
        };
        window.fetch = async (input, options = {}) => {
          const url = new URL(input, window.location.href).href;
          const headers = new Headers(options.headers);
          const cookie = jar.getCookieStringSync(url);
          if (cookie) headers.set("Cookie", cookie);
          if (options.method && options.method !== "GET")
            headers.set("Origin", window.location.origin);
          const response = await fetch(url, { ...options, headers });
          for (const cookie of response.headers.getSetCookie())
            jar.setCookieSync(cookie, url);
          return response;
        };
      },
    };
    dom = await JSDOM.fromURL(launch, domOptions);
    await until(
      () =>
        dom.window.document
          .getElementById("workspace-explanation")
          .textContent.includes("catalog.db"),
      "workspace setup explanation",
    );
    assert(
      !existsSync(path.join(root, "config/library.json")),
      "web startup must defer workspace creation",
    );
    const setupWindow = dom.window;
    let copied;
    setupWindow.navigator.clipboard = { writeText: async value => { copied = value; } };
    setupWindow.document.querySelector('[aria-label="Copy terminal command"]').click();
    assert.equal(copied, "photo-copy serve --configure");
    const workspaceField = setupWindow.document.getElementById("workspace");
    const submitSetup = () =>
      setupWindow.document
        .getElementById("workspace-form")
        .dispatchEvent(
          new setupWindow.Event("submit", { bubbles: true, cancelable: true }),
        );
    workspaceField.value = path.join(root, "takeout");
    submitSetup();
    await until(
      () =>
        setupWindow.document
          .getElementById("setup-error")
          .textContent.includes("empty/new folder"),
      "reject Takeout ZIP folder as workspace",
    );
    workspaceField.value = path.join(root, "library");
    submitSetup();
    await until(
      () => setupNavigation === 1,
      "open workspace and navigate to library",
    );
    assert.equal(
      JSON.parse(readFileSync(path.join(root, "config/library.json")))
        .setupMode,
      "web",
    );
    dom.window.close();
    dom = await JSDOM.fromURL(new URL("/", launch).href, domOptions);
    const window = dom.window;
    const $ = (id) => window.document.getElementById(id);
    const submit = (id) =>
      $(id).dispatchEvent(
        new window.Event("submit", { bubbles: true, cancelable: true }),
      );
    await until(
      () => $("cards").textContent.includes("library is empty"),
      "initial local catalog without a session",
    );
    assert.equal(
      window.location.hash,
      "",
      "local app must not require a launch token",
    );
    assert.deepEqual(
      Array.from(
        $("filters").elements.status.options,
        (option) => option.value,
      ),
      ["", "duplicates", "unreviewed", "ready", "trash", "pending", "migrated", "dirty", "error", "google-dates", "warnings"],
    );
    $("poll").value = "0";
    $("poll").dispatchEvent(new window.Event("change"));
    assert.equal($("activity").hidden, true, "idle activity banner is hidden");
    const stickyHeader = $("page-header");
    const stickyHeaderStyle = window.getComputedStyle(stickyHeader);
    assert.equal(stickyHeaderStyle.position, "sticky", "header and activity stick together");
    assert.equal(stickyHeaderStyle.top, "0px", "header stack sticks at the viewport top");
    assert.equal($("activity").previousElementSibling.tagName, "HEADER", "activity follows the page header");
    assert.equal($("activity").parentElement, stickyHeader, "activity shares the sticky header stack");
    assert.equal($("restart-app").closest("header").parentElement, stickyHeader, "restart stays above activity in the same stack");
    assert.equal($("restart-app").closest("header").hidden, false, "restart stays outside the activity region");
    assert.equal($("message").hidden, true, "empty feedback is hidden");
    const originalFetch = window.fetch;
    const idleStatus = await (await originalFetch("/api/status")).json();
    let simulatedJob;
    let livePages = 0;
    window.fetch = async (input, options) => {
      if (input.startsWith("/api/items?") && simulatedJob.running) livePages++;
      if (input === "/api/status") {
        return { ok: true, json: async () => ({ ...idleStatus, job: simulatedJob }) };
      }
      return originalFetch(input, options);
    };
    try {
      for (const [running, error] of [[true, ""], [false, ""], [true, ""], [false, "Synthetic import failure"]]) {
        simulatedJob = { id: error ? "synthetic-failed-job" : "synthetic-job", kind: "Import", running, done: running ? 1 : 2, total: 2, error };
        await window.eval("status()");
        assert.equal($("activity").hidden, false, "activity remains until dismissed");
        assert.equal($("activity-dismiss").textContent, running ? "Dismiss for now" : "Dismiss");
        if (running) {
          $("activity-dismiss").click();
          assert($("activity").hidden);
          $("show-activity").click();
          assert(!$("activity").hidden);
        }
        assert.equal($("progress").hidden, !running);
        const activityStyle = window.getComputedStyle($("activity"));
        assert.equal(activityStyle.position, "static", "activity flows beneath the header inside the sticky stack");
        if (!running && !error) assert.equal($("job").textContent, "Import finished · 2/2");
      }
      assert.equal(livePages, 2, "refresh gallery on every running status update");
      assert.equal($("job-error").textContent, "Synthetic import failure");
      assert.equal($("job-error").hidden, false);
      window.eval('message("Labels saved locally.")');
      assert.equal($("job-error").textContent, "Synthetic import failure");
      assert.equal($("message").textContent, "Labels saved locally.");
      window.eval('message("")');
      let now = 0;
      window.performance.now = () => now;
      try {
        simulatedJob = {id:"eta", kind:"Migrate selection", running:true, done:0, total:10, migrationBytes:50*1024*1024};
        await window.eval("status()");
        assert.match($("job").textContent, /About 20s left/);
        now = 10000;
        simulatedJob.done = 2;
        await window.eval("status()");
        assert.match($("job").textContent, /About 32s left/);
        now = 20000;
        await window.eval("status()");
        assert.match($("job").textContent, /About 32s left/, "polling alone does not change the pace");
        simulatedJob.request = "pause";
        await window.eval("status()");
        assert.doesNotMatch($("job").textContent, /left/);
        simulatedJob.request = "";
        simulatedJob.total = 0;
        await window.eval("status()");
        assert.doesNotMatch($("job").textContent, /left/);
      } finally {
        delete window.performance.now;
      }
      simulatedJob = {id:"dates", kind:"Update photo dates", running:true, phase:"Applying capture dates",
        detail:"45743 extracted", done:17, total:42, lastProgress:Math.floor(Date.now()/1000)-60};
      await window.eval("status()");
      assert.match($("job").textContent, /running · Applying capture dates.*17\/42 matches checked.*No progress reported/);
      assert.equal($("progress").value, 17);
      assert.equal($("progress").max, 42);
      const fileProgress = '[catalog] Applying capture dates [18/42]';
      simulatedJob.lastProgress = 0;
      simulatedJob.fileProgress = fileProgress;
      simulatedJob.fileStep = "processing";
      simulatedJob.batchCounts = "warnings=2 errors=1 successes=15 failures=1 skipped=1";
      await window.eval("status()");
      assert($("job").textContent.includes(fileProgress));
      assert.equal($("job-counts").textContent, simulatedJob.batchCounts);
      assert(!$("job-counts").hidden);
      const stable = $("job").textContent;
      assert.doesNotMatch(stable, /warnings=|errors=|successes=|failures=|skipped=/);
      assert.match(stable, /About 25s left/);
      assert.doesNotMatch(stable, /processing/);
      for (const name of ["photo.png", "long".repeat(60) + ' "take".mov']) {
        simulatedJob.currentFile = name;
        await window.eval("status()");
        assert.equal($("job").textContent, stable);
        assert.equal($("job-name").textContent, name);
        assert.equal($("job-step").textContent, "processing");
        assert(!$("job-file").hidden);
        assert(!$("job-file").closest(".activity-summary"));
      }
      assert.equal($("progress").value, 17, "current item is still pending");
      $("activity-dismiss").click();
      assert($("activity").hidden);
      simulatedJob = {...simulatedJob, running:false, phase:"", batchCounts:"", detail:"12 dates corrected"};
      await window.eval("status()");
      assert(!$("activity").hidden);
      assert.match($("job").textContent, /finished · 12 dates corrected/);
      assert($("job-file").hidden);
      assert($("job-counts").hidden);
    } finally {
      window.fetch = originalFetch;
    }
    $("takeout").value = path.join(root, "takeout");
    $("source-name").value = "Personal";
    submit("source-form");
    await until(
      () =>
        $("takeout-source").options.length === 2 &&
        !$("import-selected").disabled,
      "saved Takeout source",
    );
    $("import-selected").click();
    await until(async () => {
      const s = await (await window.fetch("/api/status")).json();
      return s.job.kind && !s.job.running;
    }, "Takeout extraction");
    await window.eval("status()");
    await until(
      () => $("cards").textContent.includes("photo.png"),
      "imported card",
    );
    assert.equal($("total").textContent, "1");
    assert.match($("job").textContent, /finished with warnings.*1 extracted.*Unverified dates: 1/);
    assert.equal($("job-counts").textContent, "2 warnings");
    assert(!$("job").textContent.includes("0/0"));
    assert($("cards").textContent.includes("Import warnings"));
    const approval = () => $("cards").querySelector('[aria-label="Ready for migration"]');
    for (const ready of [true, false]) {
      const control = approval();
      control.click();
      await until(() => approval() !== control && approval()?.checked === ready, "toggle migration readiness");
      assert($("cards").textContent.includes(ready ? "Ready" : "Unreviewed"));
    }
    await window.eval("load()");
    assert.equal(approval().checked, false);
    const selectItem = $("cards").querySelector(".select-item");
    $("refresh").dataset.cloud = "yes";
    selectItem.click();
    assert.equal($("migrate").disabled, false, "can migrate an unchecked item directly");
    // A fresh document in the same tab inherits session storage, but no JS state.
    async function checkReload(selected) {
      const reloaded = await JSDOM.fromURL(window.location.href, {
        ...domOptions,
        beforeParse(next) {
          domOptions.beforeParse(next);
          for (const [key, value] of Object.entries(window.sessionStorage))
            next.sessionStorage.setItem(key, value);
        },
      });
      try {
        const doc = reloaded.window.document;
        // A finished job can render cards before the startup storage and gallery requests finish.
        await until(() => doc.querySelector(".select-item") && reloaded.window.eval("timer != null"),
          "reloaded gallery and scheduled polling");
        assert.equal(doc.querySelector(".select-item").checked, selected);
        assert.equal(doc.getElementById("select-page").checked, selected);
        assert.equal(doc.getElementById("selected").textContent, selected ? "1 selected" : "0 selected");
        assert.equal(doc.getElementById("labels").disabled, !selected);
        doc.querySelector(".media-name").click();
        assert.equal(doc.getElementById("edit-select").checked, selected);
      } finally {
        reloaded.window.close();
      }
    }
    await checkReload(true);
    selectItem.click();
    await checkReload(false);
    assert.equal($("migrate").disabled, true, "migration requires a selection");
    $("refresh").dataset.cloud = "";
    $("job-details").open = true;
    await until(() => $("job-log").textContent.includes("parsing JSON sidecar"), "expand log");
    assert.match($("job-log").textContent, /Extraction completed with warnings[^\n]*\n\[catalog\] Indexing media/);
    assert.doesNotMatch($("job-log").textContent, /\[google-takeout\] Import completed/);
    function filterLog(container, level) {
      const select = container.querySelector(".log-filter select");
      select.value = level;
      select.dispatchEvent(new window.Event("change"));
      return container.querySelector(".activity-log");
    }
    const currentLog = filterLog($("job-log"), "problems");
    await until(() => currentLog.textContent.includes("WARNING: parsing JSON sidecar"), "show problems");
    assert.doesNotMatch(currentLog.textContent, /Import Takeout started/);
    filterLog($("job-log"), "error");
    await until(() => currentLog.textContent === "No log entries match this level.", "show empty error filter");
    filterLog($("job-log"), "");
    await until(() => currentLog.textContent.includes("Import Takeout started"), "clear log filter");
    $("job-details").open = false;
    await window.eval("status()");
    assert(!$("job-details").open);
    $("activity-dismiss").click();
    await until(() => $("activity").hidden, "dismiss result");
    await window.eval("status()");
    assert($("activity").hidden);
    $("activity-history").click();
    await until(() => $("history-list").querySelector("details"), "activity history");
    $("history-list").querySelector("details").open = true;
    await until(() => $("history-list").textContent.includes("parsing JSON sidecar"), "recover dismissed log");
    const historyLog = filterLog($("history-list"), "warning");
    await until(() => historyLog.textContent.includes("WARNING: parsing JSON sidecar"), "filter recovered log");
    assert.doesNotMatch(historyLog.textContent, /Import Takeout started/);
    function backdrop(dialog) {
      const { left, top } = dialog.getBoundingClientRect();
      for (const type of ["pointerdown", "click"]) {
        dialog.dispatchEvent(new window.MouseEvent(type, {
          clientX: left - 1, clientY: top - 1, bubbles: true,
        }));
      }
    }
    for (const dialog of window.document.querySelectorAll("dialog")) {
      const label = dialog.id === "duplicate" ? "Cancel import" : "Close";
      const close = dialog.querySelector(`[aria-label="${label}"]`);
      assert.equal(close.textContent.trim(), "×", dialog.id);
    }
    $("history-title").click();
    assert($("history").open);
    backdrop($("history"));
    assert(!$("history").open);
    $("restart-app").click();
    assert($("restart-confirm").open);
    $("close-restart").click();
    assert(!$("restart-confirm").open);
    const thumbnail = $("cards").querySelector(".thumbnail");
    const thumbnailImage = thumbnail.querySelector("img");
    const openPreview = thumbnail.querySelector(".open-preview");
    assert.equal(openPreview.getAttribute("aria-label"), "Preview Album/photo.png");
    assert.equal(thumbnailImage.getAttribute("loading"), "lazy");
    const imageResponse = await window.fetch(thumbnailImage.src);
    assert.equal(imageResponse.status, 200);
    assert.equal(imageResponse.headers.get("content-type"), "image/png");
    openPreview.click();
    assert.equal($("editor").open, true);
    assert.equal($("preview").querySelector("img").src, thumbnailImage.src);
    const dateButton = $("edit-date");
    const dateField = $("media-date");
    const originalDate = dateField.value;
    assert($("date-field").hidden);
    assert.equal(window.getComputedStyle($("date-field")).display, "none");
    assert.equal(dateButton.getAttribute("aria-expanded"), "false");
    dateButton.click();
    assert(!$("date-field").hidden && !dateButton.hidden);
    assert.notEqual(window.getComputedStyle($("date-field")).display, "none");
    assert.equal(dateButton.getAttribute("aria-expanded"), "true");
    dateField.value = "2001-02-03T04:05:06";
    const draftDate = dateField.value;
    dateButton.click();
    assert($("date-field").hidden && !dateButton.hidden);
    assert.equal(window.getComputedStyle($("date-field")).display, "none");
    assert.equal(dateButton.getAttribute("aria-expanded"), "false");
    dateButton.click();
    assert.equal(dateField.value, draftDate);
    dateField.value = originalDate;
    dateButton.click();
    assert(!$("item-warnings").hidden);
    assert.match($("warning-list").textContent, /Personal.*photo.png.*metadata JSON/);
    $("close-editor").click();
    assert(!$("editor").open);
    openPreview.click();
    const title = $("media-title").value;
    $("media-title").value = "Draft";
    $("close-editor").click();
    assert($("unsaved").open);
    backdrop($("unsaved"));
    assert(!$("unsaved").open && $("editor").open);
    assert.equal($("media-title").value, "Draft");
    $("media-title").value = title;
    backdrop($("editor"));
    assert(!$("editor").open && !$("unsaved").open);
    openPreview.click();
    $("media-description").value = "Draft";
    $("editor").dispatchEvent(new window.Event("cancel", { cancelable: true }));
    assert($("unsaved").open);
    $("discard-unsaved").click();
    assert(!$("editor").open && !$("unsaved").open);
    openPreview.click();
    assert.equal($("media-description").value, "");
    $("category").value = "Draft";
    $("discard-editor").click();
    assert(!$("editor").open && !$("unsaved").open);
    thumbnailImage.dispatchEvent(new window.Event("error"));
    assert.equal(thumbnail.firstElementChild.textContent, "Preview unavailable");
    assert(!thumbnail.querySelector(".fullscreen-toggle"));
    assert(thumbnail.querySelector(".media-actions > button"), "actions survive a missing preview");
    const realFetch = window.fetch;
    const sourceStatus = await (await window.fetch("/api/status")).json();
    assert.equal(sourceStatus.takeoutDirectory, path.join(root, "takeout"));
    $("takeout").value = "unsaved directory edit";
    let statusRefreshed = false;
    const statusObserver = new window.MutationObserver(() => {
      statusRefreshed = true;
    });
    statusObserver.observe($("destination"), { childList: true });
    $("reload").click();
    await until(() => statusRefreshed, "explicit status refresh");
    statusObserver.disconnect();
    assert.equal(
      $("takeout").value,
      "unsaved directory edit",
      "status must preserve an in-progress directory edit",
    );

    $("cards").querySelector(".media-name").click();
    assert.equal($("editor").open, true);
    $("category").value = "Travel";
    const tags = $("tags");
    const options = $("tag-options");
    function typeTags(value, caret = value.length) {
      tags.focus();
      tags.value = value;
      tags.setSelectionRange(caret, caret);
      tags.dispatchEvent(new window.Event("input"));
    }
    function comboKey(key, field = tags) {
      const event = new window.KeyboardEvent("keydown", { key, cancelable: true });
      field.dispatchEvent(event);
      assert(event.defaultPrevented, key + " should stay in the tag editor");
    }
    typeTags("Family");
    assert(options.hidden);
    comboKey("Enter");
    assert.equal(tags.value, "Family, ");
    typeTags(tags.value + "Summer");
    backdrop($("editor"));
    assert($("unsaved").open);
    $("keep-editing").click();
    assert.equal(tags.value, "Family, Summer");
    $("close-editor").click();
    window.fetch = async (input, options) =>
      input === "/api/edit"
        ? new Response("Could not save draft", { status: 500 })
        : realFetch(input, options);
    $("save-unsaved").click();
    await until(() => $("item-error").textContent === "Could not save draft", "save failure");
    window.fetch = realFetch;
    assert($("editor").open && !$("unsaved").open);
    assert.equal(tags.value, "Family, Summer");
    $("close-editor").click();
    assert($("unsaved").open);
    $("save-unsaved").click();
    await until(
      () => !$("editor").open && $("cards").textContent.includes("summer"),
      "saved labels",
    );
    assert.equal(approval().checked, false, "editing respects explicit uncheck");
    assert($("known-tags").querySelector('option[value="family"]'));
    assert($("known-tags").querySelector('option[value="summer"]'));
    $("filters").elements.tag.value = "missing";
    $("filters").elements.tag.dispatchEvent(new window.Event("input", { bubbles: true }));
    await until(
      () => $("cards").textContent.includes("No media matches"),
      "empty filtered state",
    );
    assert.equal($("cards").querySelectorAll(".thumbnail").length, 0);
    for (const suffix of ["", "-top"]) {
      assert.equal($("page" + suffix).textContent, "0 results");
      assert($("previous" + suffix).disabled && $("next" + suffix).disabled);
    }
    $("filters").elements.tag.value = "family";
    $("filters").elements.tag.dispatchEvent(new window.Event("input", { bubbles: true }));
    await until(
      () => $("cards").textContent.includes("photo.png"),
      "exact-tag query",
    );
    $("cards").querySelector(".media-name").click();
    assert.equal(tags.value, "family, summer");
    const category = $("category");
    const categories = $("category-options");
    const bank = $("all-tags");
    assert.deepEqual([...bank.children].map((b) => b.value), ["family", "summer"]);
    assert.equal(bank.querySelectorAll('[aria-pressed="true"]').length, 2);
    category.focus();
    category.value = "rav";
    category.dispatchEvent(new window.Event("input"));
    // A queued close from a previous edit can arrive after reopening.
    $("editor").dispatchEvent(new window.Event("close"));
    assert(!categories.hidden);
    assert($("preview").firstElementChild);
    assert.equal(categories.firstElementChild.textContent, "Travel");
    categories.firstElementChild.click();
    assert.equal(category.value, "Travel");
    category.value = "";
    comboKey("ArrowDown", category);
    comboKey("Tab", category);
    assert.equal(category.value, "Travel");
    assert(categories.hidden);
    assert($("editor").open);
    typeTags("");
    comboKey("Escape");
    comboKey("ArrowDown");
    assert.equal(options.childElementCount, 2);
    comboKey("Tab");
    assert.equal(tags.value, "family, ");
    assert.equal(bank.firstElementChild.getAttribute("aria-pressed"), "true");
    assert.equal(bank.lastElementChild.getAttribute("aria-pressed"), "false");
    const tab = new window.KeyboardEvent("keydown", { key: "Tab", cancelable: true });
    tags.dispatchEvent(tab);
    assert(!tab.defaultPrevented, "Tab should navigate when no option is active");
    // jsdom has no layout. Simulate a dialog with the field near its lower edge.
    const dialog = $("editor");
    const panel = $("tag-bank");
    dialog.getBoundingClientRect = () => ({ top: 100, bottom: 360 });
    panel.getBoundingClientRect = () => ({ top: 450 });
    tags.getBoundingClientRect = () => ({ top: 290, bottom: 330, height: 40 });
    Object.defineProperty(options, "offsetHeight", { value: 80, configurable: true });
    typeTags("family,");
    assert.equal(options.childElementCount, 2);
    assert(options.classList.contains("above"), "open above the dialog edge");
    tags.getBoundingClientRect = () => ({ top: 140, bottom: 180, height: 40 });
    dialog.dispatchEvent(new window.Event("scroll"));
    assert(!options.classList.contains("above"), "use the space below after scrolling");
    delete dialog.getBoundingClientRect;
    delete panel.getBoundingClientRect;
    delete tags.getBoundingClientRect;
    delete options.offsetHeight;
    typeTags("family, su");
    assert.equal(options.childElementCount, 1);
    assert.equal(bank.firstElementChild.value, "family", "saved tags stay visible");
    comboKey("ArrowDown");
    comboKey("Tab");
    assert.equal(tags.value, "family, summer, ");
    bank.firstElementChild.click();
    assert.equal(tags.value, "summer, ");
    bank.firstElementChild.click();
    assert.equal(tags.value, "summer, family, ");
    assert.equal(bank.querySelectorAll('[aria-pressed="true"]').length, 2);
    typeTags("beach, M");
    assert.equal(tags.getAttribute("aria-expanded"), "true");
    assert.deepEqual([...options.children].map((o) => o.textContent), [
      "family",
      "summer",
    ]);
    options.lastElementChild.click();
    assert.equal(tags.value, "beach, summer, ");
    assert.equal(window.document.activeElement, tags);
    assert(options.hidden);
    typeTags(tags.value + "fam");
    comboKey("ArrowDown");
    assert.equal($(tags.getAttribute("aria-activedescendant")).textContent, "family");
    comboKey("Enter");
    assert.equal(tags.value, "beach, summer, family, ");
    assert.equal(tags.selectionStart, tags.value.length);
    assert.equal(tags.getAttribute("aria-expanded"), "false");
    assert($("editor").open);
    typeTags("beach, m, winter", 8);
    comboKey("ArrowUp");
    comboKey("Enter");
    assert.equal(tags.value, "beach, summer, winter");
    assert.equal(tags.selectionStart, "beach, summer, ".length);
    typeTags("family, su");
    comboKey("Escape");
    assert(options.hidden);
    assert.equal(tags.value, "family, su");
    typeTags("family, sunrise");
    assert(options.hidden);
    comboKey("Enter");
    assert.equal(tags.value, "family, sunrise, ");
    $("category").value = "";
    $("tags").value = "";
    const discard = $("discard-editor");
    const save = discard.nextElementSibling;
    assert.equal(save.type, "submit");
    assert.equal(save.textContent, "Save");
    save.click();
    await until(
      () =>
        !$("editor").open &&
        $("cards").textContent.includes("No media matches"),
      "cleared labels",
    );
    assert(
      !$("known-tags").querySelector("option"),
      "unused tags must disappear from suggestions",
    );
    assert(
      $("known-categories").querySelector('option[value="Travel"]'),
      "removed categories must remain suggestions",
    );
    assert.equal($("migrate").disabled, true, "offline mode cannot upload");

    assert.equal($("google-dates"), null, "Google Photos dates are applied by import");
    const personalSource = $("takeout-source").value;
    execFileSync("python3", [
      "-c",
      `import pathlib,sys,zipfile
root=pathlib.Path(sys.argv[1]); target=root/'work-takeout';target.mkdir()
with zipfile.ZipFile(root/'takeout'/'takeout.zip') as z:
    media=next(z.read(n) for n in z.namelist() if n.endswith('photo.png'))
with zipfile.ZipFile(target/'takeout.zip','w') as z:
    z.writestr('Takeout/Google Photos/Photos from 2024/photo.png',media+b'other account')
    z.writestr('Takeout/Google Photos/Photos from 2024/shared.png',media)
`,
      root,
    ]);
    $("filters").elements.tag.value = "";
    $("source-name").value = "Work account";
    $("takeout").value = path.join(root, "work-takeout");
    submit("source-form");
    await until(
      () =>
        $("takeout-source").options.length === 3 &&
        $("source-filter").value === $("takeout-source").value,
      "second source saved and selected",
    );
    assert.notEqual($("takeout-source").value, personalSource);
    await until(() => $("total").textContent === "0" && $("cards").textContent.includes("No media matches"),
      "empty source in a populated workspace");
    await window.eval("load()");
    assert.equal(window.document.querySelectorAll(".workspace-total").length, 3);
    for (const label of window.document.querySelectorAll(".workspace-total"))
      assert.equal(label.textContent, "(1 total)");
    const activeSource = $("takeout-source").value;
    $("clear-filters").click();
    await until(() => $("cards").textContent.includes("photo.png"), "show media hidden by source filter");
    assert.equal($("source-filter").value, "");
    assert.equal($("takeout-source").value, activeSource);
    $("source-filter").value = activeSource;
    await window.eval("load()");
    const previousImport = (await (await window.fetch("/api/status")).json())
      .job.id;
    $("import-selected").click();
    await until(() => $("import-confirm").open, "workspace options");
    $("combine-import").click();
    await until(() => $("duplicate").open, "shared photo");
    $("rename-duplicate").click();
    await until(async () => {
      const s = await (await window.fetch("/api/status")).json();
      return s.job.id && s.job.id !== previousImport && !s.job.running;
    }, "second account extraction");
    await window.eval("status()");
    await window.eval("load()");
    await until(
      () =>
        $("total").textContent === "2" &&
        $("cards").querySelectorAll(".media-name").length === 2,
      "second account media",
    );
    // The full queue must lock even when the items response is unchanged.
    const migrationStatus = await (await originalFetch("/api/status")).json();
    const migrationIds = [...$("cards").querySelectorAll(".select-item")].map(
      (input) => input.id.slice("select-item-".length));
    const cardFor = (id) => $("select-item-" + id).closest(".card");
    const [first, second] = migrationIds;
    // Simulate a large filtered response without importing thousands of files.
    const snapshot = {
      token: "filtered", undoLimit: 1280, trashed: false,
      rows: Array.from({ length: 40000 }, (_, i) => ({
        id: migrationIds[i] || i.toString(16).padStart(64, "0"), size: 10,
      })),
    };
    const oldConfirm = window.confirm;
    const prompts = [];
    let submitted;
    window.confirm = text => { prompts.push(text); return false; };
    window.fetch = (input, options) => {
      if (input.startsWith("/api/selection/all?") || input === "/api/selection/filtered")
        return Promise.resolve({ ok: true, json: async () => snapshot });
      if (input === "/api/review") {
        submitted = JSON.parse(options.body);
        return Promise.resolve({ ok: true, json: async () => ({ ok: true }) });
      }
      return originalFetch(input, options);
    };
    try {
      window.eval("page.matched = 40000; selectionState()");
      assert(!$("select-all").hidden);
      await $("select-all").onclick();
      assert.equal(window.eval("selected.size"), 40000);
      assert(!$("undo-warning").hidden && $("mark-duplicates").disabled);
      cardFor(first).querySelector(".select-item").click();
      await window.eval("selected.clear(); restoreSelection(" + JSON.stringify(migrationStatus.workspaceId) + ")");
      assert.equal(window.eval("selected.size"), 39999);
      assert(!window.eval("selected.has(" + JSON.stringify(first) + ")"));
      await $("trash-selection").onclick();
      assert.match(prompts[0], /cannot be undone/);
      assert.equal(submitted, undefined);
      assert.equal(window.eval("selected.size"), 39999);
      window.confirm = () => true;
      await $("trash-selection").onclick();
      assert.equal(submitted.token, "filtered");
      assert.equal(submitted.ids, undefined);
      assert.equal(submitted.confirmed, true);
      assert.equal(Buffer.from(submitted.excluded, "base64")[0], 1);
      assert.equal(window.eval("selected.size"), 0);
      assert($("undo-warning").hidden);
    } finally {
      window.fetch = originalFetch;
      window.confirm = oldConfirm;
    }
    const job = { id: "live-migration", kind: "Migrate selection", running: true, total: 2, done: 0, migratingId: first, migratingIds: [first, second] };
    window.fetch = (input, options) => input === "/api/status"
      ? Promise.resolve({ ok: true, json: async () => ({ ...migrationStatus, job: { ...job } }) })
      : originalFetch(input, options);
    try {
      cardFor(first).querySelector(".select-item").click();
      cardFor(first).querySelector(".media-name").click();
      $("media-title").value = "Draft";
      await window.eval("status()");
      assert.equal($("selected").textContent, "0 selected");
      assert(!$("migration-controls").hidden);
      assert(!$("pause-migration").hidden && !$("stop-migration").hidden);
      job.request = "pause";
      await window.eval("status()");
      assert(!$("continue-migration").hidden && $("pause-migration").hidden);
      assert.match($("job").textContent, /pausing after current item/);
      delete job.request;
      assert($("edit-select").disabled && $("media-title").disabled);
      assert(!$("edit-migrating").hidden && !$("close-editor").disabled);
      assert.equal(cardFor(first).querySelector(".badge.migrating").textContent, "migrating");
      assert([...cardFor(first).querySelectorAll("button, input")].every((el) => el.disabled));
      assert.equal(cardFor(second).querySelector(".badge.migrating").textContent, "migrating");
      assert([...cardFor(second).querySelectorAll("button, input")].every((el) => el.disabled));
      assert($("select-page").disabled);
      await window.eval("load()");
      assert.equal($("cards").querySelectorAll(".card.migrating").length, 2);
      job.migratingId = second;
      job.migratingIds = [second];
      await window.eval("status()");
      assert.equal($("media-title").value, "Draft");
      assert(!$("edit-select").disabled && $("edit-migrating").hidden);
      $("discard-editor").click();
      assert(!cardFor(first).classList.contains("migrating"));
      assert(cardFor(second).classList.contains("migrating"));
      cardFor(second).querySelector(".media-name").click();
      assert(!$("editor").open);
      $("select-page").click();
      assert.equal($("selected").textContent, "1 selected");
      assert(cardFor(first).querySelector(".select-item").checked);
      assert(!cardFor(second).querySelector(".select-item").checked);
      $("select-page").click();
      await window.eval("load()");
      assert(cardFor(second).querySelector(".select-item").disabled);
      job.running = false;
      await window.eval("status()");
      assert(!$("cards").querySelector(".migrating"));
      assert(!cardFor(second).querySelector(".select-item").disabled);
    } finally {
      window.fetch = originalFetch;
    }
    const pair = $("mark-duplicates");
    assert(pair.disabled);
    const checks = $("cards").querySelectorAll(".select-item");
    checks[0].click();
    assert(pair.disabled);
    checks[1].click();
    assert.equal(pair.textContent, "Mark as duplicates");
    assert(!pair.disabled);
    pair.click();
    await until(() => $("message").textContent.includes("Linked 2 items"), "mark duplicates");
    const linked = await (await window.fetch("/api/items?status=duplicates")).json();
    assert.equal(linked.matched, 2);
    for (const check of $("cards").querySelectorAll(".select-item")) check.click();
    assert.equal(pair.textContent, "Remove duplicate link");
    pair.click();
    await until(() => $("message").textContent.includes("Manual link removed"), "unlink duplicates");
    async function saveLabels() {
      const card = $("cards").firstElementChild;
      save.click();
      await until(() => !$("editor").open && !card.isConnected, "saved item labels");
    }
    for (const [index, extra] of ["beach", "snow"].entries()) {
      $("cards").querySelectorAll(".media-name")[index].click();
      category.value = "Travel";
      typeTags("family, " + extra);
      await saveLabels();
    }
    $("select-page").click();
    $("labels").click();
    const chip = (tag) => bank.querySelector('button[value="' + tag + '"]');
    assert.equal(category.value, "Travel");
    assert.equal(tags.value, "family");
    assert.equal(chip("family").getAttribute("aria-pressed"), "true");
    for (const tag of ["beach", "snow"])
      assert.equal(chip(tag).getAttribute("aria-pressed"), "mixed");
    typeTags("x".repeat(81));
    save.click();
    await until(() => $("item-error").textContent.includes("80 bytes"), "rejected bulk edit");
    assert.equal($("selected").textContent, "2 selected");
    discard.click();
    assert($("select-page").checked, "discard leaves selection intact");
    $("labels").click();
    typeTags("family, beach");
    assert.equal(chip("beach").getAttribute("aria-pressed"), "true");
    typeTags("family, summer");
    assert.equal(chip("beach").getAttribute("aria-pressed"), "mixed");
    await saveLabels();
    const savedTags = async () => {
      const result = await (await window.fetch("/api/items")).json();
      return result.items.map(item => item.tags.join(",")).sort();
    };
    assert.deepEqual(await savedTags(), ["beach,family,summer", "family,snow,summer"]);
    function assertDeselected() {
      assert.equal($("selected").textContent, "0 selected");
      assert(!$("select-page").checked);
      assert(!$("cards").querySelector(".select-item:checked"));
      assert($("labels").disabled);
      assert(!Object.keys(window.sessionStorage).some(key => key.startsWith("selection:")));
    }
    assertDeselected();
    $("select-page").click();
    $("labels").click();
    chip("beach").click();
    assert.equal(chip("beach").getAttribute("aria-pressed"), "true");
    assert.equal(tags.value, "family, summer, beach, ");
    chip("beach").click();
    assert.equal(chip("beach").getAttribute("aria-pressed"), "false");
    assert.equal(tags.value, "family, summer, ");
    typeTags("family, summer");
    $("close-editor").click();
    assert($("unsaved").open, "removing only a mixed tag is an edit");
    $("keep-editing").click();
    chip("snow").click();
    assert.equal(chip("snow").getAttribute("aria-pressed"), "true");
    assert(tags.value.includes("snow"));
    chip("family").click();
    await saveLabels();
    assert.deepEqual(await savedTags(), ["snow,summer", "snow,summer"]);
    assertDeselected();
    $("cards").querySelector(".select-item").click();
    $("labels").click();
    category.value = "Home";
    await saveLabels();
    assertDeselected();
    $("select-page").click();
    $("labels").click();
    assert.equal(category.value, "");
    assert.match(category.placeholder, /Multiple/);
    assert.equal(tags.value, "snow, summer");
    await saveLabels();
    const edited = await (await window.fetch("/api/items")).json();
    assert.deepEqual(edited.items.map(item => item.category).sort(), ["Home", "Travel"]);
    $("takeout-source").value = personalSource;
    $("takeout-source").dispatchEvent(new window.Event("change"));
    await until(
      () =>
        $("total").textContent === "1" &&
        $("source-filter").value === personalSource,
      "switch back to personal account",
    );
    assert($("cards").textContent.includes("Personal"));
    for (const label of window.document.querySelectorAll(".workspace-total"))
      assert.equal(label.textContent, "(2 total)");
    const allMedia = await (await window.fetch("/api/items")).json();
    assert.equal(
      allMedia.total,
      2,
      "shared media deduplicates across accounts",
    );

    assert.equal(window.document.querySelector("h1").textContent, "photo-copy");
    assert.equal($("gallery-setup").hidden, true);
    window.navigator.clipboard = { writeText: async value => { copied = value; } };
    function checkCopy(container, label, expected) {
      copied = undefined;
      const button = $(container).querySelector(`button[aria-label="Copy ${label}"]`);
      assert(button, label);
      assert.equal(button.type, "button");
      assert(button.querySelector('svg[aria-hidden="true"]'), label);
      assert.equal(button.textContent, "");
      button.click();
      assert.equal(copied, expected, label);
    }
    assert.equal($("storage-panel").hidden, false);
    assert.equal($("storage-disclosure").open, true, "storage starts expanded");
    assert($("bucket-requirements").textContent.includes("ACLs disabled"));
    assert.deepEqual(Array.from($("storage-disclosure").querySelectorAll("h2, h3"), el => el.textContent),
      ["S3 bucket", "DynamoDB table", "s3-photo-gallery API settings", "Backups"]);
    assert($("table-settings").contains($("connected-backups")));
    assert.equal($("storage-disclosure").querySelector("button").id, "check-credentials");
    $("check-credentials").click();
    await until(() => $("credential-status").textContent.includes("123456789012"), "default profile verified");
    assert.equal(JSON.parse(readFileSync(mock.state)).creates.length, 0);
    $("bucket-source").value = "create";
    $("bucket-source").dispatchEvent(new window.Event("change"));
    $("storage-name").value = "photo-copy-ui";
    $("storage-region").value = "us-east-1";
    $("storage-table").value = "synthetic-catalog";
    assert.equal($("catalog-version").value, "2");
    assert.equal($("storage-backup-days").disabled, true);
    $("table-source").value = "create";
    $("storage-backups").value = "enable";
    $("storage-backups").dispatchEvent(new window.Event("change"));
    assert.equal($("storage-backup-days").disabled, false);
    assert.equal($("storage-backup-days").value, "35");
    assert.equal($("format-help").querySelector("a").href, "https://github.com/industrial-curiosity/s3-photo-gallery");
    submit("storage-form");
    await until(() => $("storage-confirm").open, "review storage proposal");
    assert($("storage-proposal").textContent.includes("123456789012"));
    checkCopy("storage-confirm", "bucket policy", $("storage-policy").textContent);
    checkCopy("storage-proposal", "AWS account ID", "123456789012");
    assert.match($("storage-proposal").textContent, /v2 for s3-photo-gallery/);
    assert.match($("storage-backup-review").textContent, /paid.*35 days/);
    assert.equal($("gallery-recommendation").hidden, false);
    assert.equal($("gallery-recommendation").querySelector("a").href,
      "https://github.com/industrial-curiosity/s3-photo-gallery");
    assert.equal(
      JSON.parse(readFileSync(mock.state)).creates.length,
      0,
      "review must not create resources",
    );
    backdrop($("storage-confirm"));
    assert(!$("storage-confirm").open);
    assert.match($("storage-feedback").textContent, /canceled/);
    $("table-source").value = "existing";
    $("storage-backups").value = "keep";
    $("storage-backups").dispatchEvent(new window.Event("change"));
    $("catalog-version").value = "1";
    submit("storage-form");
    await until(() => $("storage-confirm").open, "repeat review");
    assert.match($("storage-proposal").textContent, /v1 legacy/);
    assert.equal($("gallery-recommendation").hidden, true);
    $("cancel-storage").click();
    assert.equal(JSON.parse(readFileSync(mock.state)).creates.length, 0);
    if (gallery) $("catalog-version").value = "2";
    submit("storage-form");
    await until(() => $("storage-confirm").open, "review replacement proposal");
    $("apply-storage").click();
    await until(async () => {
      const status = await (await window.fetch("/api/status")).json();
      return status.cloud;
    }, "connect newly configured storage");
    const awsState = JSON.parse(readFileSync(mock.state));
    assert.equal(awsState.creates.length, 1);
    assert.equal(awsState.writes.length, 6);
    assert.equal(awsState.wrong_profile, false);
    const settings = JSON.parse(
      readFileSync(path.join(root, "config/library.json")),
    );
    assert.equal(settings.profile, "default");
    assert.equal(settings.catalogVersion, gallery ? 2 : 1);
    $("reload").click();
    await until(() => !$("connected-backups").hidden, "connected table controls");
    assert.equal($("current-bucket").textContent, settings.bucket);
    assert.equal($("current-table").textContent, settings.table);
    assert.equal($("current-region").textContent, settings.region);
    checkCopy("bucket-settings", "bucket name", settings.bucket);
    checkCopy("bucket-settings", "object prefix", settings.prefix);
    checkCopy("bucket-settings", "AWS region", settings.region);
    checkCopy("table-settings", "table name", settings.table);
    checkCopy("table-settings", "library", settings.library);
    assert.equal($("storage-table").closest(".storage-setup-fields").hidden, true);
    $("check-credentials").click();
    await until(() => $("credential-status").textContent.includes("123456789012"), "connected profile verified");
    $("check-backups").click();
    await until(() => !$("enable-backups").hidden, "PITR disabled");
    assert.match($("backup-status").textContent, /synthetic-catalog.*disabled/);
    $("backup-days").value = "14";
    submit("backup-form");
    await until(() => $("backup-status").textContent.includes("14 days"), "verified recovery window");
    assert.equal($("enable-backups").hidden, true);
    assert.equal(settings.bucket, awsState.creates[0]);
    assert.equal($("gallery-setup").hidden, !gallery);
    assert.equal($("backfill").hidden, !gallery);
    assert.equal($("downsample").hidden, !gallery);
    assert.equal($("preview-panel").hidden, !gallery);
    if (gallery) {
      const intake = $("source-form").closest("details");
      const previews = $("preview-panel");
      for (const panel of [intake, previews]) {
        assert.equal(panel.open, true);
        const summary = panel.querySelector("summary");
        summary.click();
        assert.equal(panel.open, false);
        assert.equal(panel === intake ? previews.open : intake.open, true);
        summary.click();
        assert.equal(panel.open, true);
      }
      const fetchBefore = window.fetch;
      const confirmBefore = window.confirm;
      const actions = [];
      const hostStatus = await (await fetchBefore("/api/status")).json();
      hostStatus.posterInstaller = { name: "Homebrew" };
      window.fetch = (path, options) => {
        if (path === "/api/status") return Promise.resolve(Response.json(hostStatus));
        if (!path.startsWith("/api/previews/")) return fetchBefore(path, options);
        actions.push([path, JSON.parse(options.body)]);
        return Promise.resolve(new Response("{}"));
      };
      $("reload").click();
      await until(() => $("install-ffmpeg").dataset.installer === "Homebrew", "Mac installer offer");
      assert(!$("poster-tools").hidden && !$("install-ffmpeg").hidden);
      window.confirm = () => false;
      await until(() => $("preview-feedback").textContent.includes("recommended defaults"), "read thumbnail configuration");
      assert($("downsample").disabled);
      window.eval(`installSnapshot({ token: "all-previews", undoLimit: 1280,
        rows: Array.from({length: 1000}, (_, i) => ({id: i.toString(16).padStart(64, "0")})) });
        selected.delete("0".repeat(64)); selectionState()`);
      assert(!$("downsample").disabled);
      const estimate = $("preview-estimate").textContent;
      assert(estimate.includes("999 selected items"));
      const size = $("preview-settings").elements.namedItem("previewSize");
      size.value = "800";
      size.dispatchEvent(new window.Event("input", {bubbles:true}));
      assert.notEqual($("preview-estimate").textContent, estimate);
      assert($("downsample").disabled);
      $("preview-defaults").click();
      assert.equal(size.value, "1024");
      assert(!$("downsample").disabled);
      await $("downsample").onclick();
      assert.deepEqual(actions, []);
      window.confirm = text => text.includes("billable") && text.includes("999");
      await $("downsample").onclick();
      const [route, payload] = actions.pop();
      assert.equal(route, "/api/previews/downsample");
      assert.equal(payload.token, "all-previews");
      assert.equal(payload.confirmed, true);
      assert.equal(Buffer.from(payload.excluded, "base64")[0], 1);
      $("clear-selection").click();
      window.confirm = () => false;
      $("install-ffmpeg").click();
      $("backfill").click();
      assert.deepEqual(actions, []);
      window.confirm = text => text.includes("charges");
      $("backfill").click();
      assert.deepEqual(actions, [["/api/previews/backfill", { confirm: true }]]);
      window.confirm = text => text.includes("Homebrew");
      hostStatus.posterInstaller = null;
      $("install-ffmpeg").click();
      assert.deepEqual(actions[1], ["/api/previews/install", { installer: "Homebrew" }]);
      await until(() => $("poster-tools").hidden, "installer dismissed after verification");
      window.confirm = confirmBefore;
      window.fetch = fetchBefore;
    }
    if (gallery) {
      await until(() => !$("gallery-output").hidden, "automatic v2 configuration");
      assert.equal($("gallery-values").closest("details"), $("storage-disclosure"));
      assert.deepEqual(Array.from($("gallery-values").querySelectorAll("dt"), el => el.textContent),
        ["bucket", "table", "prefix", "library", "catalogId", "generation", "origins", "verifiers"]);
      assert($("load-gallery-config").querySelector("svg"));
      assert.equal($("gallery-origin").value, "");
      assert.equal($("gallery-validation").textContent, "");
      assert.equal($("gallery-origin").placeholder, "https://photos.industrialcuriosity.com");
      assert.equal($("gallery-json").value, "");
      assert($("gallery-export").hidden);
      $("gallery-origin").value = "https://example.org/path";
      $("gallery-origin").dispatchEvent(new window.Event("input"));
      assert.equal($("gallery-json").value, "");
      assert($("gallery-export").hidden);
      checkCopy("gallery-values", "catalogId", "synthetic");
      assert.match($("gallery-validation").textContent, /HTTPS origin/);
      $("gallery-origin").value = "https://example.org";
      $("gallery-origin").dispatchEvent(new window.Event("input"));
      const config = JSON.parse($("gallery-json").value);
      assert.deepEqual(config.api, {
        bucket: settings.bucket, table: settings.table, library: settings.library,
        prefix: settings.prefix, catalogId: "synthetic", generation: "1",
        origins: ["https://example.org"], verifiers: {},
      });
      for (const [key, value] of Object.entries(JSON.parse($("gallery-json").value).api)) {
        checkCopy("gallery-values", key, typeof value === "string" ? value : JSON.stringify(value));
      }
      $("copy-gallery-config").click();
      assert.deepEqual(JSON.parse(copied).api.origins, ["https://example.org"]);
      await until(() => $("copy-gallery-config").classList.contains("copied"), "clipboard success icon");
      const fetchGallery = window.fetch;
      window.fetch = (path, ...options) => path === "/api/storage/gallery"
        ? Promise.resolve(new Response("Catalog verification failed", { status: 502 }))
        : fetchGallery(path, ...options);
      $("load-gallery-config").click();
      await until(() => $("gallery-feedback").textContent.includes("Catalog verification failed"), "refresh failure");
      assert($("gallery-output").hidden);
      assert.equal($("gallery-json").value, "");
      assert.equal($("gallery-values").childElementCount, 0);
      window.fetch = fetchGallery;
      $("storage-disclosure").open = false;
      $("storage-disclosure").open = true;
      await until(() => !$("gallery-output").hidden, "recheck on storage reopen");
      assert.deepEqual(JSON.parse($("gallery-json").value).api.origins, ["https://example.org"]);
    }
    $("monthly-settings").open = true;
    if (gallery) {
      const changes = () => JSON.parse(readFileSync(mock.state)).iam || [];
      await until(() => !$("setup-role").hidden, "missing default role");
      $("setup-role").click();
      await until(() => $("role-confirm").open, "role review");
      assert.equal($("role-account").textContent, "123456789012");
      $("role-cancel").click();
      assert.deepEqual(changes(), []);
      for (const name of ["restricted", "missing", ""]) {
        $("snapshot-role").value = name;
        $("snapshot-role").dispatchEvent(new window.Event("input"));
        $("lookup-role").click();
        await until(() => !$("lookup-role").disabled, "role lookup");
        assert.equal($("setup-role").hidden, !!name);
      }
      $("setup-role").click();
      await until(() => $("role-confirm").open, "role confirmation");
      $("role-create").click();
      await until(() => $("role-status").textContent.includes("Created AWSBackupDefaultServiceRole"), "default role created");
      const [create, backup, restore] = changes();
      assert.equal(create.Path[0], "/service-role/");
      assert.equal(create.RoleName[0], "AWSBackupDefaultServiceRole");
      assert.deepEqual(JSON.parse(create.AssumeRolePolicyDocument[0]).Statement,
        [{Effect:"Allow", Principal:{Service:"backup.amazonaws.com"}, Action:"sts:AssumeRole"}]);
      assert.equal(backup.PolicyArn[0], "arn:aws:iam::aws:policy/service-role/AWSBackupServiceRolePolicyForBackup");
      assert.equal(restore.PolicyArn[0], "arn:aws:iam::aws:policy/service-role/AWSBackupServiceRolePolicyForRestores");
      assert.equal(changes().length, 3);
    } else {
      await until(() => $("role-status").textContent.includes("Found AWSBackupDefaultServiceRole"), "automatic IAM role lookup");
      assert($("setup-role").hidden);
    }
    assert.equal($("snapshot-role").value, "");
    checkCopy("role-status", "role ARN", "arn:aws:iam::123456789012:role/service-role/AWSBackupDefaultServiceRole");
    $("snapshot-tier").value = "cold";
    $("snapshot-tier").dispatchEvent(new window.Event("change"));
    $("snapshot-retain").value = "119";
    submit("monthly-snapshot");
    assert.equal($("snapshot-confirm").open, false);
    assert.match($("snapshot-feedback").textContent, /90 days/);
    $("snapshot-retain").value = "120";

    const snapshotFetch = window.fetch;
    let current = null;
    let applied;
    window.fetch = async (input, options) => {
      if (input !== "/api/storage/snapshot") return snapshotFetch(input, options);
      const body = JSON.parse(options.body);
      if (body.review) {
        return Response.json({ current, revision: "checked", id: current ? "plan" : "" });
      }
      applied = body;
      return Response.json({ identifier: "plan", message: "Schedule updated" });
    };
    submit("monthly-snapshot");
    await until(() => $("snapshot-confirm").open, "new schedule review");
    assert.equal($("snapshot-apply").textContent, "Create monthly plan");
    assert.match($("snapshot-review").textContent, /cold storage after 30 days/);
    assert.match($("snapshot-review").textContent, /AWSBackupDefaultServiceRole/);
    assert.equal($("snapshot-pricing").href, "https://aws.amazon.com/backup/pricing/");
    $("snapshot-cancel").click();
    current = { day: 12, retain: 120, vault: "Default", coldAfter: 30,
      role: "arn:aws:iam::123456789012:role/service-role/AWSBackupDefaultServiceRole" };
    submit("monthly-snapshot");
    await until(() => $("snapshot-confirm").open, "existing schedule review");
    assert.match($("snapshot-review").textContent, /Day 12 at 05:00 UTC/);
    assert.equal($("snapshot-review").querySelectorAll(".changed").length, 1);
    assert.match($("snapshot-review").querySelector(".changed").textContent, /Day 1 at/);
    assert.equal($("snapshot-apply").textContent, "Apply changes");
    assert.equal(applied, undefined);
    $("snapshot-apply").click();
    await until(() => $("snapshot-feedback").textContent.includes("Schedule updated"), "apply schedule");
    assert.equal(applied.revision, "checked");
    assert.equal(applied.confirmed, true);
    assert.equal(applied.day, 1);
    current.day = 1;
    submit("monthly-snapshot");
    await until(() => $("snapshot-confirm").open, "unchanged schedule");
    assert.match($("snapshot-review").textContent, /No changes needed/);
    assert($("snapshot-apply").hidden);
    $("snapshot-cancel").click();
    window.fetch = snapshotFetch;
    $("snapshot-name").value = "test-snapshot";
    submit("manual-snapshot");
    assert.equal($("snapshot-pricing").href, "https://aws.amazon.com/dynamodb/pricing/");
    $("snapshot-apply").click();
    await until(() => $("snapshot-feedback").textContent.includes("synthetic-arn-test-snapshot"), "manual snapshot request");
    checkCopy("snapshot-feedback", "Snapshot ARN", "synthetic-arn-test-snapshot");
    window.navigator.clipboard.writeText = async () => { throw new Error("Clipboard denied"); };
    const fallback = $("credential-status").querySelector("button");
    fallback.click();
    await until(() => $("credential-status").textContent.includes("Ctrl+C"), "manual copy feedback");
    assert.equal(window.getSelection().toString(), "123456789012");
    // The storage fixture cannot verify uploaded media. Leave one real failed
    // checkpoint alongside an unrelated item and reopen the embedded UI.
    const retryItem = allMedia.items[0];
    const start = await window.fetch("/api/migrate", {
      method: "POST", headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ ids: [retryItem.id] }),
    });
    assert.equal(start.status, 202);
    const currentJob = async () => (await (await window.fetch("/api/status")).json()).job;
    await until(async () => !(await currentJob()).running, "failed upload checkpoint");
    const failed = await currentJob();
    assert(failed.error);
    const reopened = await JSDOM.fromURL(window.location.href, domOptions);
    try {
      const doc = reopened.window.document;
      const dialog = doc.getElementById("resume-migration");
      await until(() => dialog.open, "resume prompt at startup");
      assert.match(dialog.querySelector("summary").textContent, /^1 item remaining/);
      assert.equal(dialog.querySelector("li").textContent, retryItem.name);
      assert(dialog.textContent.includes(settings.bucket));
      doc.getElementById("resume-later").click();
      assert(!dialog.open);
      await reopened.window.eval("status()");
      assert(!dialog.open, "ordinary polls must not reopen the prompt");
      doc.getElementById("check-credentials").click();
      await until(() => dialog.open, "resume prompt after credential check");
      assert.equal((await currentJob()).id, failed.id, "offering resume must not start an upload");
      const resume = dialog.querySelector("#resume-batches button");
      resume.click();
      assert(resume.disabled);
      await until(async () => !dialog.open && (await currentJob()).id !== failed.id, "resume with one click");
      await until(async () => !(await currentJob()).running, "resumed migration finished");
      assert.equal((await currentJob()).total, 1, "unrelated items stay out of the retry");
    } finally {
      reopened.window.close();
    }
    assert.deepEqual(errors, [], "client-side errors");
    console.log(
      "UI DOM integration passed: web workspace setup, library workflows, live Takeout source switching, storage review/cancel/confirmation, default-profile creation, saved settings, and live cloud connection.",
    );
  } finally {
    if (dom) dom.window.close();
    if (
      child &&
      child.pid &&
      child.exitCode === null &&
      child.signalCode === null
    ) {
      const stopped = once(child, "exit");
      child.kill("SIGTERM");
      await stopped;
    }
    if (
      mockChild &&
      mockChild.pid &&
      mockChild.exitCode === null &&
      mockChild.signalCode === null
    ) {
      const stopped = once(mockChild, "exit");
      mockChild.kill("SIGTERM");
      await stopped;
    }
    rmSync(root, { recursive: true, force: true });
  }
})().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});
