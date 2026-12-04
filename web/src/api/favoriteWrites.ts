import { getLoginSession } from "./loginSession";

let revision = 0;
const pending = new Map<string | null, number>();
const listeners = new Set<() => void>();

export function subscribeToFavoriteWrites(listener: () => void) {
  listeners.add(listener);
  return () => listeners.delete(listener);
}

export function favoriteWriteRevision() {
  return revision;
}

export function hasPendingFavoriteWrites() {
  return (pending.get(getLoginSession()) ?? 0) > 0;
}

function notify() {
  revision++;
  listeners.forEach((listener) => listener());
}

// The server can update multiple versions for a single track ID, so invalidate
// all track favorite reads, including reads for a different page or version.
export async function trackFavoriteWrite<T>(itemType: string, write: () => Promise<T>): Promise<T> {
  if (itemType !== "track") return write();
  const session = getLoginSession();
  pending.set(session, (pending.get(session) ?? 0) + 1);
  notify();
  try {
    return await write();
  } finally {
    const remaining = (pending.get(session) ?? 1) - 1;
    if (remaining === 0) pending.delete(session);
    else pending.set(session, remaining);
    notify();
  }
}
