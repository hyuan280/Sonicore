const sessionKey = "sonicore_login_session";
const sessionChanged = "sonicore:login-session-changed";

export function subscribeToLoginSession(listener: () => void) {
  const onStorage = (event: StorageEvent) => {
    if (event.key === null || event.key === sessionKey || event.key === "token") listener();
  };
  window.addEventListener("storage", onStorage);
  window.addEventListener(sessionChanged, listener);
  return () => {
    window.removeEventListener("storage", onStorage);
    window.removeEventListener(sessionChanged, listener);
  };
}

export function beginLoginSession(): string {
  const id = Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) =>
    byte.toString(16).padStart(2, "0"),
  ).join("");
  localStorage.setItem(sessionKey, id);
  // Login and registration install the access token in the same turn.
  queueMicrotask(() => window.dispatchEvent(new Event(sessionChanged)));
  return id;
}

export function getLoginSession(): string | null {
  if (!localStorage.getItem("token")) return null;
  // Existing installations may have credentials from before session IDs.
  return localStorage.getItem(sessionKey) ?? beginLoginSession();
}

export function clearLoginSession() {
  for (const key of ["token", sessionKey, "refresh_token", "session_token", "role"]) {
    localStorage.removeItem(key);
  }
  window.dispatchEvent(new Event(sessionChanged));
}
