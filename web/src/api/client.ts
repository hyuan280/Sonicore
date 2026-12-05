import type {
  AlbumDetailResponse,
  ArtistDetailResponse,
  PlaylistDetailResponse,
  PluginConfigResponse,
} from "../types";
import type { PlayerTrack, PlayerTrackQueueMode } from "../stores/player";
import { clearLoginSession, getLoginSession } from "./loginSession";
import { trackFavoriteWrite } from "./favoriteWrites";

export type LyricsSource = "embedded" | "sidecar" | "network" | "user";
export interface LyricsSlots {
  slots: { source: LyricsSource; lyrics: string; format: string; error?: string }[];
  active_source: LyricsSource | "";
  can_write: boolean;
}
export type UserLyricsInput =
  { lyrics: string; format: "txt" | "lrc" } | { source: Exclude<LyricsSource, "user"> };

export type CoverPreviewSource = "embedded" | "network";

function trackCoverPath(trackId: string) {
  return `/api/data/tracks/${encodeURIComponent(trackId)}/cover`;
}

export interface ManagedLibrary {
  id: string;
  name: string;
  owner_id: string;
  path?: string;
  track_count: number;
  last_scan_errors: number;
  can_scan: boolean;
}

const BASE = "";
const FAVORITE_WRITE_TIMEOUT_MS = 15_000;
const PLAYLIST_CREATION_TIMEOUT_MS = 15_000;
const USER_PLAYLISTS_PATH = "/api/user/playlists";
const AUTH_REFRESH_TIMEOUT_MS = 15_000;

function waitForRequest<T>(request: Promise<T>, signal?: AbortSignal | null): Promise<T> {
  if (!signal) return request;
  return new Promise((resolve, reject) => {
    const onAbort = () => reject(signal.reason);
    signal.addEventListener("abort", onAbort, { once: true });
    if (signal.aborted) onAbort();
    void request.then(resolve, reject).finally(() => signal.removeEventListener("abort", onAbort));
  });
}

function assertLoginSession(session: string | null) {
  if (getLoginSession() !== session) throw new DOMException("Login session changed", "AbortError");
}

// fetchWithAuth performs a fetch with the stored bearer token and, on 401,
// attempts one token refresh before retrying. skipRefresh is used by the
// login/register endpoints where a 401 is a normal outcome.
async function fetchWithAuth(
  path: string,
  init: RequestInit = {},
  opts: { skipRefresh?: boolean; session?: string | null } = {},
): Promise<Response> {
  const session = opts.session === undefined ? getLoginSession() : opts.session;
  const doFetch = (token: string | null) => {
    init.signal?.throwIfAborted();
    assertLoginSession(session);
    const headers = new Headers(init.headers);
    if (token) headers.set("Authorization", `Bearer ${token}`);
    return fetch(BASE + path, { ...init, headers });
  };
  const originalToken = localStorage.getItem("token");
  let res = await doFetch(originalToken);
  assertLoginSession(session);
  if (res.status === 401 && !opts.skipRefresh && session) {
    const currentToken = localStorage.getItem("token");
    const refreshed = currentToken && currentToken !== originalToken;
    init.signal?.throwIfAborted();
    const canRetry = refreshed || (await waitForRequest(tryRefresh(session), init.signal));
    init.signal?.throwIfAborted();
    assertLoginSession(session);
    if (canRetry) {
      res = await doFetch(localStorage.getItem("token"));
      assertLoginSession(session);
    }
  }
  return res;
}

// handleSessionExpiry applies the shared policy for a failed token refresh:
// the session is considered dead — clear the session keys (only) and bounce
// to the login page.
function handleSessionExpiry(session: string | null) {
  if (getLoginSession() !== session) return;
  clearLoginSession();
  window.location.href = "/login";
}

async function request(
  path: string,
  opts: RequestInit = {},
  session = getLoginSession(),
): Promise<any> {
  const headers = new Headers(opts.headers);
  if (
    !headers.has("Content-Type") &&
    !(opts.body instanceof FormData) &&
    !(opts.body instanceof Blob)
  ) {
    headers.set("Content-Type", "application/json");
  }

  const skipRefresh = ["/api/auth/login", "/api/auth/register", "/api/auth/logout"].includes(path);
  const res = await fetchWithAuth(path, { ...opts, headers }, { skipRefresh, session });
  opts.signal?.throwIfAborted();

  if (res.status === 401 && !skipRefresh) {
    handleSessionExpiry(session);
    throw new Error("session expired");
  }

  if (!res.ok) {
    const err = await readResponseError(res);
    opts.signal?.throwIfAborted();
    assertLoginSession(session);
    throw err;
  }

  if (res.status === 204) return null;
  const body = await res.json();
  assertLoginSession(session);
  return body;
}

async function readResponseError(res: Response) {
  const body = await res.json().catch(() => null);
  const error = typeof body?.error === "string" ? body.error : undefined;
  return Object.assign(new Error(error || statusText(res)), {
    status: res.status,
    error,
    code: typeof body?.code === "number" ? body.code : undefined,
    reason: body?.status,
  });
}

// statusText gives a readable label for HTTP failures. Browsers derive
// res.statusText from the status line, but dev proxies (Vite) often send an
// empty one, which previously surfaced as "Unknown" — so gateway errors get
// their standard names explicitly.
function statusText(res: Response): string {
  const gateway: Record<number, string> = {
    502: "Bad Gateway",
    503: "Service Unavailable",
    504: "Gateway Timeout",
  };
  return gateway[res.status] || res.statusText || `HTTP ${res.status}`;
}

// pluginLogsStream opens the SSE log stream of one plugin. onOpen fires
// when the stream is established (even with zero log lines), onLine for
// every log line (tail 50 first, then new lines), onGap when the resume
// cursor could not be located (some logs were skipped), onError when the
// server reports a stream error. cursor (the timestamp of the last record
// the client saw) resumes the stream right after that line. It uses
// fetchWithAuth because the browser's EventSource API cannot send the
// Authorization header; the caller cancels via the passed AbortSignal.
export async function pluginLogsStream(
  id: string,
  handlers: {
    onOpen?: () => void;
    onLine: (line: string) => void;
    onGap?: () => void;
    onError?: (message: string) => void;
  },
  signal: AbortSignal,
  cursor?: string,
): Promise<void> {
  const qs = cursor ? `?cursor=${encodeURIComponent(cursor)}` : "";
  const res = await fetchWithAuth(`/api/plugins/${encodeURIComponent(id)}/logs/stream${qs}`, {
    headers: { Accept: "text/event-stream" },
    signal,
  });
  if (!res.ok || !res.body) {
    throw new Error(`log stream failed: ${res.status}`);
  }
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  let opened = false;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    buf += decoder.decode(value, { stream: true });
    if (!opened) {
      opened = true;
      handlers.onOpen?.();
    }
    let idx: number;
    while ((idx = buf.indexOf("\n\n")) !== -1) {
      const raw = buf.slice(0, idx);
      buf = buf.slice(idx + 2);
      let eventType = "";
      const dataLines: string[] = [];
      for (const l of raw.split("\n")) {
        if (l.startsWith("event:")) {
          eventType = l.slice(6).trim();
        } else if (l.startsWith("data:")) {
          // Multiple data: lines in one event are joined with \n per the
          // SSE spec — that's how multi-line log records arrive.
          dataLines.push(l.slice(5).replace(/^ /, ""));
        }
        // ": ping" keepalive comments are skipped.
      }
      if (eventType === "error") {
        handlers.onError?.(dataLines.join("\n"));
        continue;
      }
      if (eventType === "gap") {
        handlers.onGap?.();
        continue;
      }
      // Every event with at least one data: line is a log line (an empty
      // line value is preserved so blank lines can be skipped by the
      // assembler, not here).
      if (dataLines.length > 0) {
        handlers.onLine(dataLines.join("\n"));
      }
    }
  }
}

// refreshInFlight merges concurrent refresh attempts into one request. The
// backend rotates refresh tokens (validate, revoke the old one, issue a new
// one), so parallel refreshes would race each other: the losers would fail
// with the revoked token and wrongly trigger handleSessionExpiry.
const refreshInFlight = new Map<string, Promise<boolean>>();

async function tryRefresh(session: string): Promise<boolean> {
  if (getLoginSession() !== session) return false;
  const pending = refreshInFlight.get(session);
  if (pending) return pending;
  const refresh = (async () => {
    const rt = localStorage.getItem("refresh_token");
    if (!rt) return false;
    const signal = AbortSignal.timeout(AUTH_REFRESH_TIMEOUT_MS);
    const response = await fetch(BASE + "/api/auth/refresh", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ refresh_token: rt }),
      signal,
    });
    // Temporary failures must leave the refresh credential available for retry.
    if (response.status >= 500 || response.status === 429) {
      throw Object.assign(new Error("Session refresh temporarily unavailable"), {
        status: response.status,
      });
    }
    const data = await response.json();
    signal.throwIfAborted();
    if (response.ok && data.token && getLoginSession() === session) {
      localStorage.setItem("token", data.token);
      localStorage.setItem("refresh_token", data.refresh_token);
      if (data.session_token) localStorage.setItem("session_token", data.session_token);
      if (data.role) localStorage.setItem("role", data.role);
      window.dispatchEvent(new Event("sonicore:auth-refreshed"));
      return true;
    }
    return false;
  })().finally(() => {
    refreshInFlight.delete(session);
  });
  refreshInFlight.set(session, refresh);
  return refresh;
}

function writeFavorites(
  action: "add" | "remove",
  itemType: string,
  itemIds: string[],
  session?: string | null,
) {
  return trackFavoriteWrite(itemType, () => {
    const controller = new AbortController();
    const { signal } = controller;
    const timeout = setTimeout(() => {
      controller.abort(new DOMException("Favorite update timed out", "TimeoutError"));
    }, FAVORITE_WRITE_TIMEOUT_MS);
    return waitForRequest(
      request(
        `/api/user/favorites/${action}`,
        {
          method: "POST",
          body: JSON.stringify({ item_type: itemType, item_ids: itemIds }),
          signal,
        },
        session,
      ),
      signal,
    ).finally(() => clearTimeout(timeout));
  });
}

function writePlaylistCreation(name: string, trackIds?: string[]) {
  const controller = new AbortController();
  const timeout = setTimeout(() => {
    controller.abort(new DOMException("Playlist creation timed out", "TimeoutError"));
  }, PLAYLIST_CREATION_TIMEOUT_MS);
  const { signal } = controller;
  return waitForRequest(
    request(USER_PLAYLISTS_PATH, {
      method: "POST",
      body: JSON.stringify({ name, track_ids: trackIds }),
      signal,
    }),
    signal,
  ).finally(() => clearTimeout(timeout));
}

// requestImage preserves API errors for callers that display them. requestBlob
// falls back to null for optional images such as avatars.
async function requestImage(path: string, signal?: AbortSignal): Promise<Blob> {
  const session = getLoginSession();
  const res = await fetchWithAuth(path, { signal }, { session });
  if (res.status === 401) handleSessionExpiry(session);
  if (!res.ok) {
    const err = await readResponseError(res);
    signal?.throwIfAborted();
    assertLoginSession(session);
    throw err;
  }
  const blob = await res.blob();
  assertLoginSession(session);
  return blob;
}

function requestBlob(path: string, signal?: AbortSignal): Promise<Blob | null> {
  return requestImage(path, signal).catch(() => null);
}

// Admin server settings are split by category. Request and response bodies are
// nested and mirror the backend's dotted keys (e.g. source.musicbrainz.enabled
// <-> {"source":{"musicbrainz":{"enabled":true}}}).
export type AdminSettingsCategory = "system" | "source" | "network" | "notification";

export interface SystemSettingsUpdate {
  system?: {
    allow_registration?: boolean;
    log?: { level?: string };
    subsonic?: { jukebox_id?: string };
    plugins?: { github_token?: string; github_token_clear?: boolean };
  };
}

export interface NeteaseSettingsUpdate {
  enabled?: boolean;
  cookie?: string;
  cookie_clear?: boolean;
  rate_limit?: string;
}

export interface SourceSettingsUpdate {
  source?: {
    musicbrainz?: { enabled?: boolean; api_url?: string; rate_limit?: string };
    netease?: NeteaseSettingsUpdate;
  };
}

export interface NetworkSettingsUpdate {
  network?: {
    proxy_url?: string;
    github?: { proxy_url?: string; use_global?: boolean };
  };
}

export interface EmailSettingsUpdate {
  enabled?: boolean;
  smtp_host?: string;
  smtp_port?: string;
  username?: string;
  password?: string;
  from_address?: string;
  from_name?: string;
  tls?: boolean;
}

export interface NotificationSettingsUpdate {
  notification?: { email?: EmailSettingsUpdate };
}

export interface AdminSettingsUpdateMap {
  system: SystemSettingsUpdate;
  source: SourceSettingsUpdate;
  network: NetworkSettingsUpdate;
  notification: NotificationSettingsUpdate;
}

export interface SystemWarning {
  severity: "info" | "warning" | "error";
  path?: string;
  library_id?: string;
  message: string;
}

export const api = {
  auth: {
    login: (d: any) => request("/api/auth/login", { method: "POST", body: JSON.stringify(d) }),
    register: (d: any) =>
      request("/api/auth/register", { method: "POST", body: JSON.stringify(d) }),
    logout: () =>
      request("/api/auth/logout", {
        method: "POST",
        body: JSON.stringify({ refresh_token: localStorage.getItem("refresh_token") ?? "" }),
      }),
    me: () => request("/api/user/me"),
    renewSession: (sessionToken?: string) =>
      request("/api/user/me", {
        method: "POST",
        body: JSON.stringify({ session_token: sessionToken || "" }),
      }),
    changePassword: (oldPw: string, newPw: string) =>
      request("/api/user/password", {
        method: "PUT",
        body: JSON.stringify({ old_password: oldPw, new_password: newPw }),
      }),
    registrationStatus: () => request("/api/auth/registration-status"),
  },
  admin: {
    systemWarnings: (recheck: boolean, signal?: AbortSignal): Promise<SystemWarning[]> =>
      request("/api/admin/system/warnings", { method: recheck ? "POST" : "GET", signal }),
    users: () => request("/api/admin/users"),
    updateRole: (id: string, role: string) =>
      request(`/api/admin/users/${id}/role`, { method: "PUT", body: JSON.stringify({ role }) }),
    getUserAvatar: (id: string) => requestBlob(`/api/admin/users/${encodeURIComponent(id)}/avatar`),
    getSettings: <C extends AdminSettingsCategory>(category: C) =>
      request(`/api/admin/settings/${category}`),
    updateSettings: <C extends AdminSettingsCategory>(category: C, s: AdminSettingsUpdateMap[C]) =>
      request(`/api/admin/settings/${category}`, { method: "PUT", body: JSON.stringify(s) }),
    testNeteaseCookie: (cookie: string, signal?: AbortSignal): Promise<{ status: string }> =>
      request("/api/admin/settings/source/netease/test", {
        method: "POST",
        body: JSON.stringify({ cookie }),
        signal,
      }),
    dirs: (dir: string) => request(`/api/admin/dirs?path=${encodeURIComponent(dir)}`),
  },
  libraries: {
    list: () => request("/api/libraries"),
    listForManagement: (signal?: AbortSignal): Promise<ManagedLibrary[]> =>
      request("/api/libraries?manage=1", { signal, cache: "no-store" }),
    get: (id: string) => request(`/api/libraries/${id}`),
    create: (d: any) => request("/api/libraries", { method: "POST", body: JSON.stringify(d) }),
    delete: (id: string) => request(`/api/libraries/${id}`, { method: "DELETE" }),
    scan: (id: string, mode?: string) =>
      request(`/api/libraries/${id}/scan${mode ? `?mode=${mode}` : ""}`, { method: "POST" }),
    scanStatus: (id: string) => request(`/api/libraries/${id}/scan/status`),
  },
  data: {
    coverState: (
      trackId: string,
      signal?: AbortSignal,
    ): Promise<{ cover_image_id: string | null; has_network_cover_source: boolean }> =>
      request(trackCoverPath(trackId), { signal }),
    currentCover: (trackId: string, signal?: AbortSignal) =>
      requestBlob(`${trackCoverPath(trackId)}/current`, signal),
    createCoverPreview: (
      trackId: string,
      source: CoverPreviewSource,
      signal?: AbortSignal,
    ): Promise<{ id: string; ttl_ms: number }> =>
      request(`${trackCoverPath(trackId)}/previews?source=${source}`, { method: "POST", signal }),
    coverPreview: (trackId: string, id: string, signal?: AbortSignal) =>
      requestImage(`${trackCoverPath(trackId)}/previews/${encodeURIComponent(id)}`, signal),
    saveCover: (trackId: string, input: File | string): Promise<{ cover_image_id: string }> =>
      typeof input === "string"
        ? request(`${trackCoverPath(trackId)}?preview=${encodeURIComponent(input)}`, {
            method: "PUT",
          })
        : request(trackCoverPath(trackId), { method: "PUT", body: input }),
    tracks: (libId?: string, page = 1, perPage = 50) =>
      request(
        `/api/data/tracks?page=${page}&per_page=${perPage}${libId ? `&libId=${encodeURIComponent(libId)}` : ""}`,
      ),
    tracksQuery: (params: Record<string, string>, signal?: AbortSignal) =>
      request(`/api/data/tracks?${new URLSearchParams(params)}`, { signal }),
    tracksByIds: (ids: string[]) =>
      request("/api/data/tracks/byids", { method: "POST", body: JSON.stringify({ ids }) }),
    artists: (page = 1, perPage = 9999) =>
      request(`/api/data/artists?page=${page}&per_page=${perPage}`),
    artist: (
      artistId: string,
      page = 1,
      perPage = 30,
      signal?: AbortSignal,
      sort = "",
    ): Promise<ArtistDetailResponse> =>
      request(
        `/api/data/artists/${artistId}?${new URLSearchParams({ page: String(page), per_page: String(perPage), sort })}`,
        { signal },
      ),
    artistQueue: (
      artistId: string,
      signal?: AbortSignal,
      sort = "",
    ): Promise<{ tracks: PlayerTrack[] }> =>
      request(
        `/api/data/artists/${encodeURIComponent(artistId)}/queue?${new URLSearchParams({ sort })}`,
        { signal },
      ),
    albums: (page = 1, perPage = 9999) =>
      request(`/api/data/albums?page=${page}&per_page=${perPage}`),
    album: (
      albumId: string,
      page = 1,
      perPage = 30,
      sort = "",
      signal?: AbortSignal,
    ): Promise<AlbumDetailResponse> =>
      request(
        `/api/data/albums/${albumId}?${new URLSearchParams({ page: String(page), per_page: String(perPage), sort })}`,
        { signal },
      ),
    lyrics: (trackId: string) =>
      request(`/api/data/tracks/lyrics?trackid=${encodeURIComponent(trackId)}`, {
        cache: "no-store",
      }),
    lyricsSlots: (trackId: string, signal?: AbortSignal): Promise<LyricsSlots> =>
      request(`/api/data/tracks/lyrics/slots?trackid=${encodeURIComponent(trackId)}`, {
        signal,
        cache: "no-store",
      }),
    saveUserLyrics: (trackId: string, input: UserLyricsInput) =>
      request("/api/data/tracks/lyrics/user", {
        method: "PUT",
        body: JSON.stringify({ trackid: trackId, ...input }),
      }),
    updateLyricsOffset: (trackId: string, offset: number) =>
      request("/api/data/tracks/lyrics", {
        method: "POST",
        body: JSON.stringify({ trackid: trackId, offset }),
      }),
    search: (q: string) => request(`/api/data/search?q=${encodeURIComponent(q)}`),
  },
  user: {
    favorites: (
      type = "track",
      page = 1,
      perPage = 30,
      { q = "", sort = "", signal }: { q?: string; sort?: string; signal?: AbortSignal } = {},
    ) => {
      const params = new URLSearchParams({
        type: type || "track",
        page: String(page),
        per_page: String(perPage),
      });
      if (q) params.set("q", q);
      if (sort) params.set("sort", sort);
      return request(`/api/user/favorites/list?${params}`, { signal });
    },
    addFavorites: (itemType: string, itemIds: string[], session?: string | null) =>
      writeFavorites("add", itemType, itemIds, session),
    removeFavorites: (itemType: string, itemIds: string[], session?: string | null) =>
      writeFavorites("remove", itemType, itemIds, session),
    checkFavorites: (ids: string[], signal?: AbortSignal, session?: string | null) =>
      request(
        "/api/user/favorites/check",
        {
          method: "POST",
          body: JSON.stringify({ ids }),
          signal,
        },
        session,
      ),
    history: (
      page = 1,
      perPage = 30,
      { q = "", sort = "", signal }: { q?: string; sort?: string; signal?: AbortSignal } = {},
    ) => {
      const params = new URLSearchParams({ page: String(page), per_page: String(perPage) });
      if (q) params.set("q", q);
      if (sort) params.set("sort", sort);
      return request(`/api/user/history/list?${params}`, { signal });
    },
    addHistory: (trackId: string, position = 0) =>
      request("/api/user/history/add", {
        method: "POST",
        body: JSON.stringify({ track_id: trackId, position }),
      }),
    deleteHistoryItems: (ids: string[]) =>
      request("/api/user/history/remove", { method: "POST", body: JSON.stringify({ ids }) }),
    playlists: () => request(USER_PLAYLISTS_PATH),
    getPlaylist: (id: string, all?: boolean): Promise<PlaylistDetailResponse> =>
      request(`/api/user/playlists/${id}${all ? "?all=1" : ""}`),
    createPlaylist: writePlaylistCreation,
    deletePlaylist: (id: string) => request(`/api/user/playlists/${id}`, { method: "DELETE" }),
    addTracksToPlaylist: (plId: string, trackIds: string[]) =>
      request(`/api/user/playlists/${plId}/tracks/add`, {
        method: "POST",
        body: JSON.stringify({ track_ids: trackIds }),
      }),
    removeTracksFromPlaylist: (plId: string, trackIds: string[]) =>
      request(`/api/user/playlists/${plId}/tracks/remove`, {
        method: "POST",
        body: JSON.stringify({ track_ids: trackIds }),
      }),
    getSettings: () => request("/api/user/settings"),
    updateSettings: (s: any) =>
      request("/api/user/settings", { method: "PUT", body: JSON.stringify(s) }),
    saveQueue: (q: {
      track_ids: string[];
      queue_idx: number;
      shuffle_order: number[];
      shuffle_idx: number;
      mode: string;
    }) => request("/api/user/queue", { method: "PUT", body: JSON.stringify(q) }),
    getQueue: (): Promise<{
      tracks?: PlayerTrack[];
      queue_idx?: number;
      shuffle_order?: number[];
      shuffle_idx?: number;
      mode?: PlayerTrackQueueMode;
    }> => request("/api/user/queue"),
    getAvatar: () => requestBlob("/api/user/avatar"),
    updateAvatar: (file: Blob) => request("/api/user/avatar", { method: "PUT", body: file }),
  },
  jukebox: {
    list: () => request("/api/jukeboxes"),
    create: (d: { name: string; device_id?: string; device_config_id?: string }) =>
      request("/api/jukeboxes", { method: "POST", body: JSON.stringify(d) }),
    get: (id: string) => request(`/api/jukeboxes/${id}`),
    update: (id: string, d: { name?: string; device_id?: string }) =>
      request(`/api/jukeboxes/${id}`, { method: "PUT", body: JSON.stringify(d) }),
    delete: (id: string) => request(`/api/jukeboxes/${id}`, { method: "DELETE" }),
    status: (id: string) => request(`/api/jukeboxes/${id}/status`),
    play: (id: string, trackId: string) =>
      request(`/api/jukeboxes/${id}/play/${trackId}`, { method: "POST" }),
    stop: (id: string) => request(`/api/jukeboxes/${id}/stop`, { method: "POST" }),
    next: (id: string) => request(`/api/jukeboxes/${id}/next`, { method: "POST" }),
    prev: (id: string) => request(`/api/jukeboxes/${id}/prev`, { method: "POST" }),
    volume: (id: string, v: number) =>
      request(`/api/jukeboxes/${id}/volume`, {
        method: "PUT",
        body: JSON.stringify({ volume: v }),
      }),
    mode: (id: string, m: string) =>
      request(`/api/jukeboxes/${id}/mode`, { method: "PUT", body: JSON.stringify({ mode: m }) }),
    queue: (id: string, ids?: string[]) =>
      ids
        ? request(`/api/jukeboxes/${id}/queue`, {
            method: "POST",
            body: JSON.stringify({ track_ids: ids }),
          })
        : request(`/api/jukeboxes/${id}/queue`),
    clearQueue: (id: string) => request(`/api/jukeboxes/${id}/queue`, { method: "DELETE" }),
    removeFromQueue: (id: string, idx: number) =>
      request(`/api/jukeboxes/${id}/queue/${idx}`, { method: "DELETE" }),
    shuffle: (id: string) => request(`/api/jukeboxes/${id}/shuffle`, { method: "POST" }),
    setQueue: (id: string, trackIds: string[]) =>
      request(`/api/jukeboxes/${id}/queue/set`, {
        method: "PUT",
        body: JSON.stringify({ track_ids: trackIds }),
      }),
    updateSettings: (id: string, s: { path_mapping: Record<string, string> }) =>
      request(`/api/jukeboxes/${id}/settings`, { method: "PUT", body: JSON.stringify(s) }),
    audioDevices: () => request("/api/audio/devices"),
    // device configs
    deviceConfigs: () => request("/api/audio/device/configs"),
    availableDeviceConfigs: () => request("/api/audio/device/configs/available"),
    createDeviceConfig: (d: {
      name: string;
      device_type: string;
      device_id: string;
      driver: string;
      config?: Record<string, string>;
    }) => request("/api/audio/device/configs", { method: "POST", body: JSON.stringify(d) }),
    updateDeviceConfig: (id: string, d: any) =>
      request(`/api/audio/device/configs/${id}`, { method: "PUT", body: JSON.stringify(d) }),
    deleteDeviceConfig: (id: string) =>
      request(`/api/audio/device/configs/${id}`, { method: "DELETE" }),
  },
  notifications: {
    channels: () => request("/api/notifications/channels"),
    setChannelEnabled: (type: string, enabled: boolean) =>
      request(`/api/notifications/channels/${encodeURIComponent(type)}/enabled`, {
        method: "PUT",
        body: JSON.stringify({ enabled }),
      }),
    test: (channel: string, to: string[], config?: Record<string, unknown>) =>
      request("/api/notifications/test", {
        method: "POST",
        body: JSON.stringify({ channel, to, config }),
      }),
    getPreferences: () => request("/api/notifications/preferences"),
    updatePreferences: (prefs: Record<string, { roles?: string[]; channels?: string[] }>) =>
      request("/api/notifications/preferences", {
        method: "PUT",
        body: JSON.stringify({ preferences: prefs }),
      }),
    getUserPrefs: () => request("/api/notifications/user-prefs"),
    updateUserPref: (prefs: { category: string; enabled: boolean }[]) =>
      request("/api/notifications/user-prefs", {
        method: "PUT",
        body: JSON.stringify({ prefs }),
      }),
  },
  metadata: {
    sources: () => request("/api/metadata/sources"),
    searchTrack: (body: Record<string, unknown>) =>
      request("/api/metadata/search/track", { method: "POST", body: JSON.stringify(body) }),
    searchAlbum: (body: Record<string, unknown>) =>
      request("/api/metadata/search/album", { method: "POST", body: JSON.stringify(body) }),
    reidentify: (body: Record<string, unknown>) =>
      request("/api/metadata/reidentify", { method: "POST", body: JSON.stringify(body) }),
    save: (body: Record<string, unknown>) =>
      request("/api/metadata/save", { method: "POST", body: JSON.stringify(body) }),
  },
  platform: {
    list: () => request("/api/plat/list"),
    charts: (name: string) => request(`/api/plat/${encodeURIComponent(name)}/charts`),
    chart: (name: string, id: string, page = 1, limit = 30) =>
      request(
        `/api/plat/${encodeURIComponent(name)}/charts/${encodeURIComponent(id)}?page=${page}&limit=${limit}`,
      ),
    search: (name: string, q: string, type = "track", page = 1, limit = 30) =>
      request(
        `/api/plat/${encodeURIComponent(name)}/search?q=${encodeURIComponent(q)}&type=${encodeURIComponent(type)}&page=${page}&limit=${limit}`,
      ),
    track: (name: string, id: string) =>
      request(`/api/plat/${encodeURIComponent(name)}/tracks/${encodeURIComponent(id)}`),
    artist: (name: string, id: string) =>
      request(`/api/plat/${encodeURIComponent(name)}/artists/${encodeURIComponent(id)}`),
    artistTracks: (name: string, id: string, page = 1, limit = 30) =>
      request(
        `/api/plat/${encodeURIComponent(name)}/artists/${encodeURIComponent(id)}/tracks?page=${page}&limit=${limit}`,
      ),
  },
  plugins: {
    installed: () => request("/api/plugins"),
    uninstalled: () => request("/api/plugins/uninstalled"),
    installPlugin: (id: string) =>
      request(`/api/plugins/${encodeURIComponent(id)}/install`, { method: "POST" }),
    uninstall: (id: string) =>
      request(`/api/plugins/${encodeURIComponent(id)}/uninstall`, { method: "POST" }),
    remove: (id: string) => request(`/api/plugins/${encodeURIComponent(id)}`, { method: "DELETE" }),
    setEnabled: (id: string, enabled: boolean) =>
      request(`/api/plugins/${encodeURIComponent(id)}/enabled`, {
        method: "PUT",
        body: JSON.stringify({ enabled }),
      }),
    updateConfig: (id: string, config: Record<string, unknown>) =>
      request(`/api/plugins/${encodeURIComponent(id)}/config`, {
        method: "PUT",
        body: JSON.stringify({ config }),
      }),
    getConfig: (id: string) =>
      request(`/api/plugins/${encodeURIComponent(id)}/config`) as Promise<PluginConfigResponse>,
    getForm: (id: string) => request(`/api/plugins/${encodeURIComponent(id)}/form`),
    getPage: (id: string) => request(`/api/plugins/${encodeURIComponent(id)}/page`),
    update: (id: string) =>
      request(`/api/plugins/${encodeURIComponent(id)}/update`, { method: "POST" }),
    market: () => request("/api/plugins/market"),
    // Reserved for the plugin detail page (not wired yet).
    marketDetail: (name: string) => request(`/api/plugins/market/${encodeURIComponent(name)}`),
    install: (name: string, repo: string) =>
      request("/api/plugins/install", {
        method: "POST",
        body: JSON.stringify({ name, repo }),
      }),
    repos: () => request("/api/plugins/repos"),
    addRepo: (url: string) =>
      request("/api/plugins/repos", { method: "POST", body: JSON.stringify({ url }) }),
    removeRepo: (url: string) =>
      request(`/api/plugins/repos?url=${encodeURIComponent(url)}`, { method: "DELETE" }),
  },
  tasks: {
    list: () => request("/api/tasks"),
    get: (id: string) => request(`/api/tasks/${encodeURIComponent(id)}`),
    run: (id: string) => request(`/api/tasks/${encodeURIComponent(id)}/run`, { method: "POST" }),
    setEnabled: (id: string, enabled: boolean) =>
      request(`/api/tasks/${encodeURIComponent(id)}/enabled`, {
        method: "PUT",
        body: JSON.stringify({ enabled }),
      }),
  },
};
