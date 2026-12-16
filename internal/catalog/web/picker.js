"use strict";
(() => {
  for (const id of ["workspace", "takeout"]) {
    const input = document.getElementById(id);
    if (!input) continue;
    const browse = document.createElement("button");
    browse.type = "button";
    browse.textContent = "Browse folders…";
    const status = document.createElement("p");
    status.setAttribute("role", "status");
    input.after(browse, status);
    browse.onclick = async () => {
      browse.disabled = true;
      status.textContent = "Choose a folder in the system picker on the app host.";
      try {
        const response = await fetch("/api/pick-folder", { method: "POST" });
        if (!response.ok) throw new Error(await response.text());
        const result = await response.json();
        if (!result.cancelled) {
          input.value = result.path;
          input.dispatchEvent(new Event("input", { bubbles: true }));
        }
        status.textContent = "";
      } catch (error) {
        status.textContent = error.message;
      } finally {
        browse.disabled = false;
        browse.focus();
      }
    };
  }
})();
