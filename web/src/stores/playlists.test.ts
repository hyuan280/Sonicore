import { describe, expect, it, beforeEach, vi } from "vitest";

vi.mock("../api/client", () => ({
  api: {
    user: {
      playlists: vi.fn(),
      createPlaylist: vi.fn(),
      addPlaylistCreationTracks: vi.fn(),
      deletePlaylist: vi.fn(),
    },
  },
}));

import { api } from "../api/client";
import { usePlaylists } from "./playlists";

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

  it("appends created playlist to list", async () => {
    usePlaylists.setState({ list: [] });
    mocked.createPlaylist.mockResolvedValue({ id: "new1" });
    const res = await usePlaylists.getState().create("My List");
    expect(res).toMatchObject({ id: "new1", name: "My List" });
    const list = usePlaylists.getState().list;
    expect(list).toHaveLength(1);
    expect(list[0]).toMatchObject({ id: "new1", name: "My List" });
  });

  it("refetches a stale list without dropping a playlist created during loading", async () => {
    let finishFirstLoad!: (data: { items: unknown[] }) => void;
    const oldSnapshot = new Promise<{ items: unknown[] }>((resolve) => (finishFirstLoad = resolve));
    const created = { id: "new1", name: "My List", track_ids: ["t1"] };
    mocked.playlists.mockReturnValueOnce(oldSnapshot).mockResolvedValue({ items: [created] });
    mocked.createPlaylist.mockResolvedValue({ id: created.id });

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
    let finishCreate!: (result: { id: string }) => void;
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
    finishCreate({ id: "new1" });

    expect(await creating).toEqual(serverPlaylist);
    expect(usePlaylists.getState().list).toEqual([serverPlaylist, other]);
  });

  it("returns null and keeps the list when create fails", async () => {
    usePlaylists.setState({ list: [] });
    mocked.createPlaylist.mockRejectedValue(new Error("boom"));
    const res = await usePlaylists.getState().create("My List");
    expect(res).toBeNull();
    expect(usePlaylists.getState().list).toEqual([]);
  });

  it.each([null, {}, { id: " " }])(
    "rejects invalid create responses without changing the list: %j",
    async (response) => {
      mocked.createPlaylist.mockResolvedValue(response);
      expect(await usePlaylists.getState().create("Mix")).toBeNull();
      expect(usePlaylists.getState().list).toEqual([]);
    },
  );

  it("merges an appended batch into the latest list snapshot", async () => {
    let finishAppend!: () => void;
    mocked.addPlaylistCreationTracks.mockReturnValue(
      new Promise<void>((resolve) => (finishAppend = resolve)),
    );
    const original = { id: "p1", name: "Mix", track_ids: ["removed", "kept"] };
    const append = usePlaylists.getState().addCreationTracks(original, ["added"]);
    mocked.playlists.mockResolvedValue({
      items: [{ ...original, name: "Renamed", track_ids: ["kept"] }],
    });
    await usePlaylists.getState().load(true);
    finishAppend();
    expect(await append).toEqual({ id: "p1", name: "Renamed", track_ids: ["kept", "added"] });
    expect(usePlaylists.getState().list).toEqual([
      { id: "p1", name: "Renamed", track_ids: ["kept", "added"] },
    ]);
  });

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
