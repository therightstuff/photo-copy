"use strict";

// Keep the copy target separate from its label, units and confirmation text.
function attachCopy(target, label, button = document.createElement("button")) {
  button.type = "button";
  button.classList.add("secondary", "copy-button");
  const caption = button.textContent || "Copy";
  button.textContent = caption;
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
    button.textContent = caption;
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
      button.textContent = "Copied";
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
