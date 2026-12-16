"use strict";
(() => {
  for (const id of ["workspace", "takeout"]) {
    const input = document.getElementById(id);
    if (!input) continue;
    const browse = document.createElement("button");
    browse.type = "button";
    browse.textContent = "Browse folders…";
    input.after(browse);
    browse.onclick = () => {
      const dialog = document.createElement("dialog");
      dialog.className = "folder-picker";
      const title = document.createElement("h2");
      title.textContent = "Choose folder on this host";
      const path = document.createElement("input");
      path.setAttribute("aria-label", "Folder path");
      path.value = input.value;
      const message = document.createElement("p");
      message.setAttribute("role", "status");
      const list = document.createElement("div");
      list.className = "folder-list";
      const button = (label, action) => {
        const control = document.createElement("button");
        control.type = "button";
        control.textContent = label;
        control.onclick = action;
        return control;
      };
      const choose = button("Use this folder", () => {
        input.value = path.value;
        input.dispatchEvent(new Event("input", { bubbles: true }));
        dialog.close();
      });
      let generation = 0;
      const load = async (value) => {
        const current = ++generation;
        choose.disabled = true;
        message.textContent = "Loading folders…";
        list.replaceChildren();
        try {
          const response = await fetch("/api/directories?path=" + encodeURIComponent(value));
          if (!response.ok) throw new Error(await response.text());
          const data = await response.json();
          if (current !== generation || !dialog.open) return;
          path.value = data.path;
          list.append(button("Parent folder", () => load(data.parent)));
          for (const folder of data.directories) {
            list.append(button(folder.name, () => load(folder.path)));
          }
          message.textContent = data.directories.length ? "Select a folder to open it." : "No subfolders.";
          choose.disabled = false;
        } catch (error) {
          if (current === generation) message.textContent = error.message;
        }
      };
      path.oninput = () => { choose.disabled = true; generation++; };
      path.onkeydown = (event) => {
        if (event.key === "Enter") { event.preventDefault(); load(path.value); }
      };
      dialog.append(title, path, button("Open path", () => load(path.value)), message, list,
        choose, button("Cancel", () => dialog.close()));
      dialog.onclose = () => { generation++; dialog.remove(); browse.focus(); };
      document.body.append(dialog);
      dialog.showModal();
      load(path.value);
    };
  }
})();
