"use strict";

// SVG paths inherit the button color and stay outside the accessible name.
function actionIcon(path) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("width", "18");
  svg.setAttribute("height", "18");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "1.8");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  const shape = document.createElementNS(ns, "path");
  shape.setAttribute("d", path);
  svg.append(shape);
  return svg;
}

// Keep the copy target separate from its label, units and confirmation text.
function attachCopy(target, label, button = document.createElement("button")) {
  button.type = "button";
  button.classList.add("secondary", "copy-button");
  const pages = actionIcon("M15 6V4a2 2 0 0 0-2-2H4a2 2 0 0 0-2 2v9a2 2 0 0 0 2 2h2 M10 8h10a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H10a2 2 0 0 1-2-2V10a2 2 0 0 1 2-2Z");
  button.replaceChildren(pages);
  button.setAttribute("aria-label", "Copy " + label);
  button.title = "Copy " + label + " to clipboard";
  if (!button.parentNode) target.after(button);
  const feedback = document.createElement("span");
  feedback.className = "copy-feedback";
  feedback.setAttribute("role", "status");
  button.after(feedback);
  let timer;
  let pending = false;
  function reset() {
    button.replaceChildren(pages);
    button.classList.remove("copied");
    feedback.textContent = "";
    feedback.classList.remove("manual-copy");
  }
  button.onclick = async () => {
    const read = () => target.value ?? target.textContent;
    const value = read();
    if (!value || pending) return;
    clearTimeout(timer);
    reset();
    pending = true;
    try {
      await navigator.clipboard.writeText(value);
      if (read() !== value) return;
      button.replaceChildren(actionIcon("M4 12l5 5L20 6"));
      button.classList.add("copied");
      feedback.textContent = label + " copied.";
      timer = setTimeout(reset, 2000);
    } catch {
      if (read() !== value) return;
      if (target.select) target.select();
      else window.getSelection().selectAllChildren(target);
      feedback.classList.add("manual-copy");
      feedback.textContent = "Press Ctrl+C or ⌘C to copy the selection.";
      timer = setTimeout(reset, 10000);
    } finally {
      pending = false;
    }
  };
}

function copyValue(label, value) {
  const group = document.createElement("span");
  group.className = "copy-value";
  const target = document.createElement("span");
  target.textContent = value;
  group.append(target);
  if (value) attachCopy(target, label);
  return group;
}

for (const target of document.querySelectorAll("[data-copy-label]")) {
  attachCopy(target, target.dataset.copyLabel);
}
