export const $ = (id) => document.getElementById(id);

/** Posts JSON. Throws an Error with the response's `code` and `field`. */
export async function post(path, body) {
  let response;
  try {
    response = await fetch(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
  } catch {
    throw new Error("Couldn't reach the server. Check your connection, then try again.");
  }
  let data;
  try {
    data = await response.json();
  } catch {
    throw new Error("The server couldn't finish that. Try again in a minute.");
  }
  if (!response.ok) {
    throw Object.assign(new Error(data.message), { code: data.code, field: data.field });
  }
  return data;
}

export function decode(base64url) {
  const binary = atob(base64url.replaceAll("-", "+").replaceAll("_", "/"));
  return Uint8Array.from(binary, (c) => c.charCodeAt(0));
}

export function encode(buffer) {
  let binary = "";
  for (const byte of new Uint8Array(buffer)) binary += String.fromCharCode(byte);
  return btoa(binary).replaceAll("+", "-").replaceAll("/", "_").replaceAll("=", "");
}
