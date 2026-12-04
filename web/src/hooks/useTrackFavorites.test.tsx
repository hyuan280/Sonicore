import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api } from "../api/client";
import { trackFavoriteWrite } from "../api/favoriteWrites";
import { beginLoginSession, clearLoginSession, getLoginSession } from "../api/loginSession";
import { useTrackFavorites } from "./useTrackFavorites";

vi.mock("../api/client", () => ({
  api: { user: { checkFavorites: vi.fn(), removeFavorites: vi.fn() } },
}));

let root: Root;
let state: ReturnType<typeof useTrackFavorites>;
const check = vi.mocked(api.user.checkFavorites);

function Probe({ ids }: { ids: string[] }) {
  state = useTrackFavorites(ids);
  return null;
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  root = createRoot(document.createElement("div"));
  check.mockReset();
  localStorage.setItem("token", "token-a");
  beginLoginSession();
});

afterEach(async () => {
  await act(async () => root.unmount());
  clearLoginSession();
  vi.unstubAllGlobals();
});

it("keeps favorites disabled after a read failure until retry succeeds", async () => {
  check.mockRejectedValueOnce(new Error("server error"));
  await act(async () => root.render(<Probe ids={["a"]} />));
  expect(state.failed).toBe(true);
  expect(state.disabled).toBe(true);

  check.mockResolvedValueOnce({ favorites: { a: true } });
  await act(async () => state.retry());
  expect(state.failed).toBe(false);
  expect(state.disabled).toBe(false);
  expect(state.favoriteIds.has("a")).toBe(true);
});

it("waits for a pending write after a page change and discards the older read", async () => {
  let finishOldRead!: (data: { favorites: Record<string, boolean> }) => void;
  check.mockReturnValueOnce(new Promise((resolve) => (finishOldRead = resolve)));
  await act(async () => root.render(<Probe ids={["a"]} />));

  let finishWrite!: () => void;
  let write!: Promise<void>;
  await act(async () => {
    write = trackFavoriteWrite("track", () => new Promise((resolve) => (finishWrite = resolve)));
    root.render(<Probe ids={["a", "b"]} />);
  });
  expect(state.disabled).toBe(true);
  expect(check).toHaveBeenCalledTimes(1);

  check.mockResolvedValueOnce({ favorites: { a: true } });
  await act(async () => {
    finishWrite();
    await write;
  });
  expect(check).toHaveBeenLastCalledWith(["a", "b"], expect.any(AbortSignal), getLoginSession());
  await act(async () => finishOldRead({ favorites: {} }));
  expect(state.disabled).toBe(false);
  expect(state.favoriteIds.has("a")).toBe(true);
});

it("does not reuse the confirmed state when switching back to a previous track", async () => {
  check.mockResolvedValueOnce({ favorites: { a: true } });
  await act(async () => root.render(<Probe ids={["a"]} />));
  expect(state.disabled).toBe(false);

  check.mockReturnValue(new Promise(() => {}));
  await act(async () => root.render(<Probe ids={["b"]} />));
  await act(async () => root.render(<Probe ids={["a"]} />));
  expect(state.disabled).toBe(true);
  expect(state.favoriteIds.size).toBe(0);
  expect(check).toHaveBeenCalledTimes(3);
});

it("rejects writes from a stale session even before the storage notification arrives", async () => {
  check.mockResolvedValueOnce({ favorites: { a: true } });
  await act(async () => root.render(<Probe ids={["a"]} />));
  const oldWrite = state.write;

  check.mockReturnValueOnce(new Promise(() => {}));
  await act(async () => {
    localStorage.setItem("sonicore_login_session", "session-b");
    localStorage.setItem("token", "token-b");
    expect(await oldWrite(["a"], false)).toBe(false);
    window.dispatchEvent(new StorageEvent("storage", { key: "sonicore_login_session" }));
  });
  expect(api.user.removeFavorites).not.toHaveBeenCalled();
  expect(state.disabled).toBe(true);
  expect(state.favoriteIds.size).toBe(0);
  expect(check).toHaveBeenLastCalledWith(["a"], expect.any(AbortSignal), "session-b");
});

it("keeps the last confirmed favorites visible for the same tracks while writes and refreshes settle", async () => {
  check.mockResolvedValueOnce({ favorites: { a: true, b: true } });
  await act(async () => root.render(<Probe ids={["a", "b"]} />));

  let finishWrite!: () => void;
  let write!: Promise<void>;
  await act(async () => {
    write = trackFavoriteWrite("track", () => new Promise((resolve) => (finishWrite = resolve)));
  });
  expect(state.disabled).toBe(true);
  expect(state.favoriteIds).toEqual(new Set(["a", "b"]));

  let finishRead!: (data: { favorites: Record<string, boolean> }) => void;
  check.mockReturnValueOnce(new Promise((resolve) => (finishRead = resolve)));
  await act(async () => {
    finishWrite();
    await write;
  });
  expect(state.disabled).toBe(true);
  expect(state.favoriteIds).toEqual(new Set(["a", "b"]));
  await act(async () => finishRead({ favorites: { b: true } }));
  expect(state.disabled).toBe(false);
  expect(state.favoriteIds).toEqual(new Set(["b"]));

  check.mockReturnValueOnce(new Promise(() => {}));
  await act(async () => root.render(<Probe ids={["b", "c"]} />));
  expect(state.disabled).toBe(true);
  expect(state.favoriteIds.size).toBe(0);
});
