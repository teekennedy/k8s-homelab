import { $, post } from "./common.js";

const fields = ["username", "email", "displayName"];
const form = $("accept");
// Browsers don't send the part after # to the server.
const token = location.hash.slice(1);

function show(id) {
  for (const section of document.querySelectorAll(".steps > section")) {
    section.hidden = section.id !== id;
  }
  $(id).querySelector("h1")?.focus();
}

function setError(name, message) {
  $(`${name}-error`).textContent = message;
  form.elements[name].setAttribute("aria-invalid", String(message !== ""));
}

// The server makes the final decision. These match its rules, for quick
// feedback.
function problem(name) {
  const value = form.elements[name].value.trim().normalize("NFC");
  if (name === "username") {
    const valid = value.length >= 3 && value.length <= 30 && /^[a-z][a-z0-9]*([_-][a-z0-9]+)*$/.test(value);
    return valid ? "" : "Use 3–30 lowercase letters and numbers, starting with a letter. " +
      "You can put single hyphens or underscores between them.";
  }
  if (name === "email") {
    return /^[a-z0-9][a-z0-9._%+-]*@[a-z0-9.-]+\.[a-z]{2,}$/i.test(value)
      ? "" : "Enter a valid email address, like name@example.com.";
  }
  const valid = value === "" || ([...value].length <= 64 &&
    /^\p{L}[\p{L}\p{M}\p{Nd}.'\u2019-]*( [\p{L}\p{M}\p{Nd}.'\u2019-]+)*$/u.test(value));
  return valid ? "" : "Use up to 64 characters, starting with a letter: letters, numbers, single spaces, " +
    "periods, apostrophes and hyphens.";
}

// The display name and email are blank if the link was opened again later.
function finish({ profile, jellyfin, seerr }) {
  const name = profile.displayName || profile.username;
  $("done-name").textContent = name;
  $("done-username").textContent = profile.username;
  $("done-email").textContent = profile.email || "your email address";
  $("done-wrong-email").hidden = !profile.email;
  $("done-jellyfin").hidden = !jellyfin;
  $("done-seerr").hidden = !seerr;
  $("initial").textContent = [...name][0].toUpperCase();
  $("slot").classList.add("filled");
  show("done");
}

async function lookup() {
  show("loading");
  try {
    const result = await post("/api/invite/lookup", { token });
    if (result.profile) finish(result);
    else show("welcome");
  } catch (error) {
    const unusable = error.code === "link_unusable";
    const title = $("unusable").querySelector("h1");
    title.textContent = unusable ? "This link doesn't work" : "Your invite couldn't be checked";
    $("unusable-text").textContent = error.message;
    $("retry").hidden = unusable;
    show("unusable");
  }
}

for (const name of fields) {
  const input = form.elements[name];
  input.addEventListener("blur", () => {
    if (input.value !== "") setError(name, problem(name));
  });
  input.addEventListener("input", () => {
    // Don't complain while they're still typing, but clear errors right away.
    if (input.getAttribute("aria-invalid") === "true") setError(name, problem(name));
  });
}

$("begin").addEventListener("click", () => {
  show("details");
  form.elements.username.focus();
});
$("retry").addEventListener("click", lookup);
addEventListener("hashchange", () => location.reload());

form.addEventListener("submit", async (event) => {
  event.preventDefault();
  $("form-error").textContent = "";
  for (const name of fields) setError(name, problem(name));
  const invalid = fields.find((name) => problem(name) !== "");
  if (invalid) {
    form.elements[invalid].focus();
    return;
  }
  const profile = Object.fromEntries(fields.map((name) => [name, form.elements[name].value]));
  $("create").disabled = true;
  $("progress").textContent = "Creating your account. This can take up to a minute.";
  try {
    finish(await post("/api/invite/accept", { token, profile }));
  } catch (error) {
    if (fields.includes(error.field)) {
      setError(error.field, error.message);
      form.elements[error.field].focus();
    } else if (error.code === "link_unusable") {
      lookup(); // An earlier attempt may have finished.
    } else {
      $("form-error").textContent = error.message;
    }
  } finally {
    $("create").disabled = false;
    $("progress").textContent = "";
  }
});

lookup();
