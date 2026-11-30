import { $, decode, encode, post } from "./common.js";

const DAY = 86400;
const formatDate = (date) => date.toLocaleString(undefined, { dateStyle: "medium", timeStyle: "short" });

for (const time of document.querySelectorAll("time")) {
  time.textContent = formatDate(new Date(time.dateTime));
}
for (const button of document.querySelectorAll("[data-close]")) {
  button.addEventListener("click", () => button.closest("dialog").close());
}

async function copy(button, text, errorBox) {
  // The button may still say "Copied" from the last click.
  const label = button.dataset.label ??= button.textContent;
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    errorBox.textContent = `Couldn't copy it. Copy this instead: ${text}`;
    return;
  }
  button.textContent = "Copied";
  if ($("page-status")) $("page-status").textContent = "Copied";
  setTimeout(() => { button.textContent = label; }, 2000);
}

function keyError(error) {
  if (error.name === "NotAllowedError") {
    return "The security key wasn't used in time, or the request was canceled. Try again.";
  }
  if (error.name === "InvalidStateError") return "This key is already registered here. Use a different one.";
  return error.message;
}

/** Disables a button while an action runs, and shows any error. */
async function run(button, errorBox, action) {
  errorBox.textContent = "";
  button.disabled = true;
  try {
    await action();
  } catch (error) {
    errorBox.textContent = keyError(error);
  } finally {
    button.disabled = false;
  }
}

function setUpList() {
  for (const button of document.querySelectorAll("[data-copy]")) {
    button.addEventListener("click", () => copy(button, button.dataset.copy, $("page-error")));
  }
  const dialog = $("delete-dialog");
  let key;
  for (const button of document.querySelectorAll("[data-delete]")) {
    button.addEventListener("click", () => {
      key = button.dataset.delete;
      const { label, used } = button.dataset;
      $("delete-text").textContent = used
        ? `This removes “${label}” from the list. It doesn't delete ${used}'s account.`
        : `The link for “${label}” will stop working. This can't be undone.`;
      $("delete-error").textContent = "";
      dialog.showModal();
    });
  }
  $("delete-confirm").addEventListener("click", (event) => run(event.target, $("delete-error"), async () => {
    await post(`/admin/api/invites/${encodeURIComponent(key)}/delete`, {});
    location.reload();
  }));
}

function setUpLabel(form) {
  form.addEventListener("submit", (event) => {
    event.preventDefault();
    run(event.submitter, $("label-error"), async () => {
      await post(`/admin/api/invites/${encodeURIComponent(form.dataset.key)}/label`, {
        label: form.elements.label.value,
      });
      location.assign("/admin");
    });
  });
}

function setUpGroups(boxes) {
  const named = (name) => boxes.find((box) => box.value === name);
  const requires = (box) => box.dataset.requires.split(" ").filter(Boolean);
  for (const box of boxes) {
    box.addEventListener("change", () => {
      if (box.checked) {
        for (const name of requires(box)) named(name).checked = true;
      } else {
        for (const other of boxes) {
          if (requires(other).includes(box.value)) other.checked = false;
        }
      }
    });
  }
}

function expiry(form) {
  const choice = form.elements.expiry.value;
  if (choice === "keep") return Number(form.dataset.expires);
  if (choice !== "custom") return Math.floor(Date.now() / 1000) + Number(choice) * DAY;
  const time = new Date(form.elements.custom.value).getTime();
  if (Number.isNaN(time)) throw new Error("Choose a date and time.");
  return Math.floor(time / 1000);
}

// Must match invite.Challenge in payload.go.
async function challenge(payload) {
  const prefix = new TextEncoder().encode("msng-invite-v1\0");
  const message = new Uint8Array(prefix.length + payload.length);
  message.set(prefix);
  message.set(payload, prefix.length);
  return crypto.subtle.digest("SHA-256", message);
}

async function sign(payload, credentials, rpId, signal) {
  const credential = await navigator.credentials.get({
    signal,
    publicKey: {
      challenge: await challenge(payload),
      rpId,
      allowCredentials: credentials.map((id) => ({ type: "public-key", id: decode(id) })),
      userVerification: "discouraged", // A touch, without a PIN.
      timeout: 60000,
    },
  });
  const { response } = credential;
  return {
    id: credential.id,
    rawId: encode(credential.rawId),
    type: credential.type,
    response: {
      clientDataJSON: encode(response.clientDataJSON),
      authenticatorData: encode(response.authenticatorData),
      signature: encode(response.signature),
    },
  };
}

function setUpInvite(form) {
  const dialog = $("sign-dialog");
  const boxes = [...form.querySelectorAll("[name=group]")];
  let draft;
  let signing;
  setUpGroups(boxes);
  form.elements.expiry.addEventListener("change", () => {
    const custom = form.elements.expiry.value === "custom";
    $("custom-field").hidden = !custom;
    form.elements.custom.required = custom;
  });

  async function review() {
    draft = await post("/admin/api/drafts", {
      key: form.dataset.key ?? "",
      label: (form.elements.label ?? $("only-label")).value,
      groups: boxes.filter((box) => box.checked).map((box) => box.value),
      expiresAt: expiry(form),
    });
    // Show what's in the bytes that will be signed, not what's in the form.
    draft.bytes = decode(draft.payload);
    const payload = JSON.parse(new TextDecoder().decode(draft.bytes));
    $("review-groups").textContent = payload.groups.join(", ");
    $("review-expires").textContent = formatDate(new Date(payload.expiresAt * 1000));
  }

  form.addEventListener("submit", (event) => {
    event.preventDefault();
    run(event.submitter, $("page-error"), async () => {
      await review();
      $("sign-error").textContent = "";
      dialog.showModal();
    });
  });

  // Otherwise a later touch would sign this draft while a newer one is shown.
  dialog.addEventListener("close", () => signing?.abort());

  $("sign").addEventListener("click", (event) => run(event.target, $("sign-error"), async () => {
    const { id, bytes, credentials } = draft;
    signing = new AbortController();
    const { signal } = signing;
    try {
      $("sign-status").textContent = "Touch your security key when it flashes.";
      const assertion = await sign(bytes, credentials, form.dataset.rpId, signal);
      signal.throwIfAborted();
      $("sign-status").textContent = "Saving the invite…";
      try {
        await post(`/admin/api/drafts/${encodeURIComponent(id)}/sign`, { assertion });
      } catch (error) {
        // A draft can only be sent once, so trying again needs a new review.
        dialog.close();
        $("page-error").textContent = error.message;
        return;
      }
      location.assign("/admin");
    } finally {
      $("sign-status").textContent = "";
    }
  }));
}

function setUpKeys(form) {
  async function register() {
    const name = form.elements.name.value;
    $("key-status").textContent = "Touch your security key when it flashes.";
    const credential = await navigator.credentials.create({
      publicKey: {
        // Nothing checks this challenge: the key is trusted only once its
        // config is committed.
        challenge: crypto.getRandomValues(new Uint8Array(32)),
        rp: { id: form.dataset.rpId, name: "msng.to invites" },
        user: {
          id: crypto.getRandomValues(new Uint8Array(32)),
          name: form.dataset.admin,
          displayName: name,
        },
        pubKeyCredParams: [{ type: "public-key", alg: -7 }], // ES256
        authenticatorSelection: {
          authenticatorAttachment: "cross-platform",
          residentKey: "discouraged",
          // With "discouraged", WebKit (used by Firefox on macOS) keeps asking for
          // the PIN if the key requires one to register.
          userVerification: "preferred",
        },
        attestation: "none",
        timeout: 60000,
      },
    });
    const { yaml } = await post("/admin/api/keys", {
      name,
      credential: {
        id: credential.id,
        rawId: encode(credential.rawId),
        type: credential.type,
        response: {
          clientDataJSON: encode(credential.response.clientDataJSON),
          attestationObject: encode(credential.response.attestationObject),
        },
      },
    });
    $("yaml").textContent = yaml;
    $("key-result").hidden = false;
    $("key-result").querySelector("h2").focus();
  }

  form.addEventListener("submit", (event) => {
    event.preventDefault();
    run(event.submitter, $("page-error"), async () => {
      try {
        await register();
      } finally {
        $("key-status").textContent = "";
      }
    });
  });
  $("copy-yaml").addEventListener("click", (event) => copy(event.target, $("yaml").textContent, $("page-error")));
}

if ($("delete-dialog")) setUpList();
if ($("label-form")) setUpLabel($("label-form"));
if ($("invite-form")) setUpInvite($("invite-form"));
if ($("key-form")) setUpKeys($("key-form"));
