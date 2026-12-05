import { describe, expect, it, beforeEach, afterEach, vi } from "vitest";
import { api } from "./client";
import { beginLoginSession, clearLoginSession } from "./loginSession";
import { hasPendingFavoriteWrites } from "./favoriteWrites";
import { ERROR_CODES } from "../i18n/errorCodes";

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const fetchMock = vi.fn();

describe("api client", () => {
  beforeEach(() => {
    localStorage.clear();
    fetchMock.mockReset();
    vi.stubGlobal("fetch", fetchMock);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("releases a pending favorite write when the request stalls", async () => {
    vi.useFakeTimers();
    fetchMock.mockReturnValueOnce(new Promise(() => {}));
    const write = api.user.addFavorites("track", ["track"]);
    const failure = expect(write).rejects.toMatchObject({ name: "TimeoutError" });
    expect(hasPendingFavoriteWrites()).toBe(true);
    await vi.advanceTimersByTimeAsync(15_000);
    await failure;
    expect(fetchMock.mock.calls[0][1].signal.aborted).toBe(true);
    expect(hasPendingFavoriteWrites()).toBe(false);
  });

  it("does not send a favorite write with credentials from a different login session", async () => {
    localStorage.setItem("token", "token-a");
    const sessionA = beginLoginSession();
    clearLoginSession();
    beginLoginSession();
    localStorage.setItem("token", "token-b");

    await expect(api.user.removeFavorites("track", ["track"], sessionA)).rejects.toMatchObject({
      name: "AbortError",
    });
    expect(fetchMock).not.toHaveBeenCalled();
    expect(hasPendingFavoriteWrites()).toBe(false);
  });

  it("does not retry a timed-out favorite write after shared authentication completes", async () => {
    vi.useFakeTimers();
    localStorage.setItem("token", "old");
    localStorage.setItem("refresh_token", "refresh-token");
    let completeRefresh!: (response: Response) => void;
    fetchMock.mockResolvedValueOnce(jsonResponse({}, 401)).mockReturnValueOnce(
      new Promise((resolve) => {
        completeRefresh = resolve;
      }),
    );
    const write = api.user.removeFavorites("track", ["track"]);
    const failure = expect(write).rejects.toMatchObject({ name: "TimeoutError" });
    await vi.advanceTimersByTimeAsync(15_000);
    await failure;
    expect(hasPendingFavoriteWrites()).toBe(false);
    completeRefresh(jsonResponse({ token: "new", refresh_token: "new-refresh-token" }));
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      "/api/user/favorites/remove",
      "/api/auth/refresh",
    ]);
  });

  it("sends JSON content-type without auth header when logged out", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ ok: true }));
    await api.auth.login({ username: "u", password: "p" });
    const [, opts] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(Object.fromEntries(new Headers(opts.headers))).toEqual({
      "content-type": "application/json",
    });
  });

  it("adds bearer token when present", async () => {
    localStorage.setItem("token", "tok123");
    fetchMock.mockResolvedValue(jsonResponse({ ok: true }));
    await api.auth.me();
    const [url, opts] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/user/me");
    expect(new Headers(opts.headers).get("Authorization")).toBe("Bearer tok123");
  });

  it("sends content-type for requests without a body", async () => {
    localStorage.setItem("token", "t");
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    await api.auth.logout();
    const [, opts] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(Object.fromEntries(new Headers(opts.headers))).toEqual({
      authorization: "Bearer t",
      "content-type": "application/json",
    });
  });

  it("returns parsed JSON on success", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ items: [1, 2] }));
    await expect(api.user.playlists()).resolves.toEqual({ items: [1, 2] });
  });

  it("times out playlist creation even when fetch never settles", async () => {
    vi.useFakeTimers();
    try {
      fetchMock.mockReturnValue(new Promise(() => {}));
      const creation = api.user.createPlaylist("Mix", []);
      const failure = expect(creation).rejects.toMatchObject({ name: "TimeoutError" });
      const [, options] = fetchMock.mock.calls[0] as [string, RequestInit];
      await vi.advanceTimersByTimeAsync(15_000);
      await failure;
      expect(options.signal?.aborted).toBe(true);
    } finally {
      vi.useRealTimers();
    }
  });

  it("returns null on 204", async () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
    await expect(api.auth.logout()).resolves.toBeNull();
  });

  it("throws error with status and code from body", async () => {
    fetchMock.mockResolvedValue(jsonResponse({ error: "bad thing", code: 4042 }, 404));
    const err: any = await api.auth.me().catch((e) => e);
    expect(err.message).toBe("bad thing");
    expect(err.status).toBe(404);
    expect(err.code).toBe(4042);
  });

  it("throws statusText when body has no error", async () => {
    fetchMock.mockResolvedValue(
      new Response(null, { status: 500, statusText: "Internal Server Error" }),
    );
    const err: any = await api.auth.me().catch((e) => e);
    expect(err.message).toBe("Internal Server Error");
  });

  it("retries once after a successful token refresh on 401", async () => {
    localStorage.setItem("token", "old");
    localStorage.setItem("refresh_token", "rt");
    fetchMock
      .mockResolvedValueOnce(jsonResponse({ error: "expired" }, 401))
      .mockResolvedValueOnce(jsonResponse({ token: "new", refresh_token: "newrt" }))
      .mockResolvedValueOnce(jsonResponse({ id: "u1" }));

    const res = await api.auth.me();
    expect(res).toEqual({ id: "u1" });
    expect(fetchMock).toHaveBeenCalledTimes(3);
    expect(localStorage.getItem("token")).toBe("new");
    expect(localStorage.getItem("refresh_token")).toBe("newrt");
  });

  it("shares one refresh request across concurrent 401s", async () => {
    localStorage.setItem("token", "old");
    localStorage.setItem("refresh_token", "rt");
    fetchMock
      .mockResolvedValueOnce(jsonResponse({ error: "expired" }, 401))
      .mockResolvedValueOnce(jsonResponse({ error: "expired" }, 401))
      .mockResolvedValueOnce(jsonResponse({ token: "new", refresh_token: "newrt" }))
      .mockResolvedValueOnce(jsonResponse({ id: "u1" }))
      .mockResolvedValueOnce(jsonResponse({ id: "u1" }));

    const [a, b] = await Promise.all([api.auth.me(), api.auth.me()]);
    expect(a).toEqual({ id: "u1" });
    expect(b).toEqual({ id: "u1" });
    const refreshCalls = fetchMock.mock.calls.filter(([url]) => url === "/api/auth/refresh");
    expect(refreshCalls).toHaveLength(1);
    expect(localStorage.getItem("token")).toBe("new");
  });

  it("does not retry an old session's write with the next account's credentials", async () => {
    localStorage.setItem("token", "old");
    beginLoginSession();
    let completeWrite!: (response: Response) => void;
    fetchMock.mockImplementationOnce(() => new Promise((resolve) => (completeWrite = resolve)));
    const write = api.data.saveUserLyrics("track", { lyrics: "new lyrics", format: "txt" });

    clearLoginSession();
    beginLoginSession();
    localStorage.setItem("token", "other-account");
    completeWrite(jsonResponse({}, 401));

    await expect(write).rejects.toHaveProperty("name", "AbortError");
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(localStorage.getItem("token")).toBe("other-account");
  });

  it("discards an old refresh without affecting the next session's refresh", async () => {
    localStorage.setItem("token", "old");
    localStorage.setItem("refresh_token", "old-rt");
    beginLoginSession();
    let completeRefresh!: (response: Response) => void;
    fetchMock.mockResolvedValueOnce(jsonResponse({}, 401));
    fetchMock.mockImplementationOnce(() => new Promise((resolve) => (completeRefresh = resolve)));
    const oldRequest = api.auth.me();
    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));

    clearLoginSession();
    beginLoginSession();
    localStorage.setItem("token", "other-account");
    localStorage.setItem("refresh_token", "other-rt");
    fetchMock
      .mockResolvedValueOnce(jsonResponse({}, 401))
      .mockResolvedValueOnce(
        jsonResponse({ token: "other-renewed", refresh_token: "other-renewed-rt" }),
      )
      .mockResolvedValueOnce(jsonResponse({ id: "other" }));
    await expect(api.auth.me()).resolves.toEqual({ id: "other" });
    completeRefresh(jsonResponse({ token: "old-renewed", refresh_token: "old-renewed-rt" }));
    await expect(oldRequest).rejects.toHaveProperty("name", "AbortError");
    expect(localStorage.getItem("token")).toBe("other-renewed");
    expect(localStorage.getItem("refresh_token")).toBe("other-renewed-rt");
  });

  it("clears storage and redirects to login when refresh fails", async () => {
    localStorage.setItem("token", "old");
    localStorage.setItem("refresh_token", "rt");
    fetchMock.mockResolvedValue(jsonResponse({ error: "expired" }, 401));

    const hrefSetter = vi.fn();
    Object.defineProperty(window, "location", {
      configurable: true,
      value: { href: "" },
      writable: true,
    });
    vi.spyOn(window.location, "href", "set").mockImplementation(hrefSetter);

    const err: any = await api.auth.me().catch((e) => e);
    expect(err.message).toBe("session expired");
    expect(localStorage.getItem("token")).toBeNull();
    expect(hrefSetter).toHaveBeenCalledWith("/login");
  });

  it("does not refresh on 401 from login endpoint", async () => {
    localStorage.setItem("refresh_token", "rt");
    fetchMock.mockResolvedValue(jsonResponse({ error: "bad creds" }, 401));
    const err: any = await api.auth.login({ username: "u", password: "w" }).catch((e) => e);
    expect(err.status).toBe(401);
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("keeps credentials when refresh is temporarily unavailable", async () => {
    localStorage.setItem("token", "old");
    localStorage.setItem("refresh_token", "rt");
    fetchMock.mockResolvedValueOnce(jsonResponse({}, 401));
    fetchMock.mockResolvedValueOnce(jsonResponse({}, 503));
    await expect(api.auth.me()).rejects.toHaveProperty("status", 503);
    expect(localStorage.getItem("token")).toBe("old");
    expect(localStorage.getItem("refresh_token")).toBe("rt");
  });

  it("getAvatar returns the blob on success", async () => {
    localStorage.setItem("token", "t");
    fetchMock.mockResolvedValue(new Response("img", { status: 200 }));
    const blob = await api.user.getAvatar();
    expect(blob).toBeInstanceOf(Blob);
    expect(await blob!.text()).toBe("img");
    const [url, opts] = fetchMock.mock.calls[0] as [string, RequestInit];
    expect(url).toBe("/api/user/avatar");
    expect(new Headers(opts.headers).get("Authorization")).toBe("Bearer t");
  });

  it("preserves status and business code when downloading a cover preview", async () => {
    const error = "The cover preview has expired. Fetch it again.";
    vi.mocked(fetch).mockResolvedValueOnce(
      jsonResponse({ code: ERROR_CODES.COVER_PREVIEW_EXPIRED, error }, 404),
    );
    await expect(api.data.coverPreview("track", "preview")).rejects.toMatchObject({
      status: 404,
      code: ERROR_CODES.COVER_PREVIEW_EXPIRED,
      error,
      message: error,
    });
    vi.mocked(fetch).mockResolvedValueOnce(new Response("not found", { status: 404 }));
    await expect(api.data.coverPreview("track", "preview")).rejects.toMatchObject({ status: 404 });
  });

  it("preserves the HTTP status when a gateway returns a null JSON error body", async () => {
    fetchMock.mockResolvedValueOnce(jsonResponse(null, 503));
    await expect(api.admin.systemWarnings(true)).rejects.toMatchObject({
      status: 503,
      message: "Service Unavailable",
    });
  });

  it("getAvatar returns null on 404", async () => {
    fetchMock.mockResolvedValue(new Response(null, { status: 404 }));
    await expect(api.user.getAvatar()).resolves.toBeNull();
  });

  it("getAvatar returns null on network error", async () => {
    fetchMock.mockRejectedValue(new TypeError("Failed to fetch"));
    await expect(api.user.getAvatar()).resolves.toBeNull();
  });

  it("getAvatar returns null when reading the body fails", async () => {
    fetchMock.mockResolvedValue({
      ok: true,
      status: 200,
      blob: vi.fn().mockRejectedValue(new Error("stream closed")),
    });
    await expect(api.user.getAvatar()).resolves.toBeNull();
  });

  it("getAvatar clears storage and redirects to login when refresh fails", async () => {
    localStorage.setItem("token", "old");
    localStorage.setItem("refresh_token", "rt");
    fetchMock.mockResolvedValue(jsonResponse({ error: "expired" }, 401));

    const hrefSetter = vi.fn();
    Object.defineProperty(window, "location", {
      configurable: true,
      value: { href: "" },
      writable: true,
    });
    vi.spyOn(window.location, "href", "set").mockImplementation(hrefSetter);

    await expect(api.user.getAvatar()).resolves.toBeNull();
    expect(localStorage.getItem("token")).toBeNull();
    expect(hrefSetter).toHaveBeenCalledWith("/login");
  });
});
