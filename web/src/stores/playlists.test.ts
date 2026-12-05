import { describe, expect, it, beforeEach, vi } from "vitest";

vi.mock("../api/client", () => ({
  api: {
    user: {
      playlists: vi.fn(),
      createPlaylist: vi.fn(),
      deletePlaylist: vi.fn(),
    },
  },
}));

import { api } from "../api/client";
import { usePlaylists, type Playlist } from "./playlists";

const mocked = vi.mocked(api.user);

describe("usePlaylists", () => {
  beforeEach(() => {
    usePlaylists.setState({ list: [], loading: false, loaded: false });
    vi.clearAllMocks();
  });

  it("loads playlist items once", async () => {
    mocked.playlists.mockResolvedValue({ items: [{ id: "p1", name: "Favs" }] });
    await usePlaylists.getState().load();
    expect(usePlaylists.getState().list).toEqual([{ id: "p1", name: "Favs" }]);
    expect(usePlaylists.getState().loaded).toBe(true);
  });

  it("skips reload when already loaded unless forced", async () => {
    mocked.playlists.mockResolvedValue({ items: [] });
    await usePlaylists.getState().load();
    mocked.playlists.mockResolvedValue({ items: [{ id: "p2" }] });

    await usePlaylists.getState().load();
    expect(usePlaylists.getState().list).toEqual([]);

    await usePlaylists.getState().load(true);
    expect(usePlaylists.getState().list).toEqual([{ id: "p2" }]);
  });

  it("keeps stale list and clears loading on failure", async () => {
    usePlaylists.setState({ list: [{ id: "old", name: "Old" }], loaded: true });
    mocked.playlists.mockRejectedValue(new Error("boom"));
    await usePlaylists.getState().load(true);
    expect(usePlaylists.getState().list).toEqual([{ id: "old", name: "Old" }]);
    expect(usePlaylists.getState().loading).toBe(false);
  });

  it("shares an in-flight load when the playlist page requests a refresh", async () => {
    usePlaylists.setState({ loaded: true });
    mocked.playlists.mockResolvedValue({ items: [{ id: "new", name: "Mix" }] });
    const first = usePlaylists.getState().load(true, true);
    const second = usePlaylists.getState().load(true, true);
    expect(second).toBe(first);
    await expect(second).resolves.toBe(true);
    expect(mocked.playlists).toHaveBeenCalledTimes(1);
  });

  it("appends created playlist to list", async () => {
    usePlaylists.setState({ list: [] });
    mocked.createPlaylist.mockResolvedValue({ id: "new1", name: "My List", track_ids: [] });
    const res = await usePlaylists.getState().create("My List");
    expect(res).toMatchObject({ playlist: { id: "new1", name: "My List" } });
    const list = usePlaylists.getState().list;
    expect(list).toHaveLength(1);
    expect(list[0]).toMatchObject({ id: "new1", name: "My List" });
  });

  it("refetches a stale list without dropping a playlist created during loading", async () => {
    let finishFirstLoad!: (data: { items: unknown[] }) => void;
    const oldSnapshot = new Promise<{ items: unknown[] }>((resolve) => (finishFirstLoad = resolve));
    const created = { id: "new1", name: "My List", track_ids: ["t1"] };
    mocked.playlists.mockReturnValueOnce(oldSnapshot).mockResolvedValue({ items: [created] });
    mocked.createPlaylist.mockResolvedValue(created);

    const load = usePlaylists.getState().load();
    await usePlaylists.getState().create(created.name, created.track_ids);
    const concurrentLoad = usePlaylists.getState().load(true);
    const snapshots: string[][] = [];
    const unsubscribe = usePlaylists.subscribe(({ list }) => {
      snapshots.push(list.map((p) => p.id));
    });
    try {
      finishFirstLoad({ items: [] });
      expect(await Promise.all([load, concurrentLoad])).toEqual([true, true]);
      expect(mocked.playlists).toHaveBeenCalledTimes(3);
      expect(usePlaylists.getState()).toMatchObject({
        list: [created],
        loaded: true,
        loading: false,
      });
      expect(snapshots).not.toContainEqual([]);
    } finally {
      unsubscribe();
    }
  });

  it("keeps one playlist when the list response arrives before the create response", async () => {
    let finishCreate!: (result: Playlist) => void;
    mocked.createPlaylist.mockReturnValue(new Promise((resolve) => (finishCreate = resolve)));
    const serverPlaylist = {
      id: "new1",
      name: "My List",
      track_ids: ["t1"],
      created_at: "2026-01-01",
    };
    const other = { id: "p2", name: "Other" };
    mocked.playlists.mockResolvedValue({ items: [serverPlaylist, other] });

    const creating = usePlaylists.getState().create("My List", ["t1"]);
    await usePlaylists.getState().load();
    finishCreate(serverPlaylist);

    expect(await creating).toEqual({ playlist: serverPlaylist });
    expect(usePlaylists.getState().list).toEqual([serverPlaylist, other]);
  });

  it.each([
    [new DOMException("timed out", "TimeoutError"), "failed"],
    [Object.assign(new Error("duplicate name"), { code: 315 }), "duplicate"],
  ])("refreshes a loaded list after %s", async (error, expected) => {
    usePlaylists.setState({ list: [], loaded: true });
    const created = { id: "new1", name: "My List", track_ids: ["t1"] };
    mocked.createPlaylist.mockRejectedValue(error);
    mocked.playlists.mockResolvedValue({ items: [created] });
    expect(await usePlaylists.getState().create("My List")).toEqual({ error: expected });
    await usePlaylists.getState().load();
    expect(mocked.playlists).toHaveBeenCalledTimes(1);
    expect(usePlaylists.getState().list).toEqual([created]);
  });

  it("reports unavailable tracks without refreshing the playlist list", async () => {
    mocked.createPlaylist.mockRejectedValue(
      Object.assign(new Error("track not found"), { code: 310 }),
    );
    expect(await usePlaylists.getState().create("My List", ["removed"])).toEqual({
      error: "tracksUnavailable",
    });
    expect(mocked.playlists).not.toHaveBeenCalled();
  });

  it.each([null, {}, { id: " " }])(
    "rejects invalid create responses without changing the list: %j",
    async (response) => {
      mocked.createPlaylist.mockResolvedValue(response);
      mocked.playlists.mockResolvedValue({ items: [] });
      expect(await usePlaylists.getState().create("Mix")).toEqual({ error: "failed" });
      await usePlaylists.getState().load();
      expect(usePlaylists.getState().list).toEqual([]);
    },
  );

  it("removes playlist by id", async () => {
    usePlaylists.setState({
      list: [
        { id: "p1", name: "P1" },
        { id: "p2", name: "P2" },
      ],
    });
    mocked.deletePlaylist.mockResolvedValue(null);
    const ok = await usePlaylists.getState().remove("p1");
    expect(ok).toBe(true);
    expect(usePlaylists.getState().list.map((p) => p.id)).toEqual(["p2"]);
  });

  it("keeps the list and returns false when remove fails", async () => {
    usePlaylists.setState({ list: [{ id: "p1", name: "P1" }] });
    mocked.deletePlaylist.mockRejectedValue(new Error("boom"));
    const ok = await usePlaylists.getState().remove("p1");
    expect(ok).toBe(false);
    expect(usePlaylists.getState().list.map((p) => p.id)).toEqual(["p1"]);
  });
});
