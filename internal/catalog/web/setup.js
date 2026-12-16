"use strict";
const $ = (id) => document.getElementById(id);
async function api(path, body) {
  const response = await fetch(
    "/api/" + path,
    body === undefined
      ? {}
      : {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
          },
          body: JSON.stringify(body),
        },
  );
  if (!response.ok) throw new Error(await response.text());
  return response.json();
}
(async () => {
  try {
    const setup = await api("setup");
    $("workspace-explanation").textContent = setup.explanation;
    $("workspace").value = setup.workspace;
    $("saved-destination").hidden = !setup.destination;
    $("reuse-destination").checked = !!setup.destination;
    $("destination-summary").textContent = setup.destination;
  } catch (error) {
    $("setup-error").textContent = error.message;
  }
})();
$("workspace-form").onsubmit = async (event) => {
  event.preventDefault();
  $("open-workspace").disabled = true;
  $("setup-error").textContent = "";
  try {
    await api("setup", {
      workspace: $("workspace").value,
      useSavedDestination: $("reuse-destination").checked,
    });
    location.assign("/");
  } catch (error) {
    $("setup-error").textContent = error.message;
  } finally {
    $("open-workspace").disabled = false;
  }
};
