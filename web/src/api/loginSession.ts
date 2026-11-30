const sessionKey = "sonicore_login_session";

export function beginLoginSession(): string {
  const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
    byte.toString(16).padStart(2, "0"),
  ).join("");
  localStorage.setItem(sessionKey, id);
  return id;
}

export function getLoginSession(): string | null {
  if (!localStorage.getItem("token")) return null;
  // Existing installations may have credentials from before session IDs.
  return localStorage.getItem(sessionKey) ?? beginLoginSession();
}

export function clearLoginSession() {
  for (const key of [sessionKey, "token", "refresh_token", "session_token", "role"]) {
    localStorage.removeItem(key);
  }
}
