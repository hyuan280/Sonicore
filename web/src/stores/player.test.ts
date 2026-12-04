import { describe, expect, it, beforeEach, vi } from "vitest";

vi.mock("../api/client", () => ({
  api: {
    user: {
      updateSettings: vi.fn(),
      saveQueue: vi.fn(),
      getQueue: vi.fn(),
      getSettings: vi.fn(),
    },
    data: {
      lyrics: vi.fn(),
      updateLyricsOffset: vi.fn(),
    },
  },
}));

import { api } from "../api/client";
import { rememberTrackCover, restorePlayerState, usePlayer } from "./player";
import type { PlayerTrack } from "./player";

const mockedUser = vi.mocked(api.user);
const mockedData = vi.mocked(api.data);

function track(id: string): PlayerTrack {
  return { id, title: `Track ${id}`, duration: 100, suffix: "mp3" };
}

const initialState = {
  track: null as PlayerTrack | null,
  queue: [] as PlayerTrack[],
  queueIdx: 0,
  shuffleOrder: [] as number[],
  shuffleIdx: 0,
  playing: false,
  position: 0,
  volume: 0.8,
  mode: "normal" as "normal" | "all" | "one" | "shuffle",
  playEpoch: 0,
  playbackIntent: 0,
  currentPlaylistId: null as string | null,
  lyrics: "",
  lyricsFormat: "",
  lyricsOffset: 0,
  lyricsOffsetReady: false,
  lyricsOffsetError: false,
};

function isPermutation(order: number[], length: number): boolean {
  if (order.length !== length) return false;
  const sorted = [...order].sort((a, b) => a - b);
  return sorted.every((v, i) => v === i);
}

describe("player store", () => {
  beforeEach(() => {
    usePlayer.setState(initialState);
    localStorage.clear();
    vi.resetAllMocks();
    mockedUser.updateSettings.mockResolvedValue(null);
    mockedUser.saveQueue.mockResolvedValue(null);
    mockedData.lyrics.mockResolvedValue({ lyrics: "", format: "lrc", lyrics_offset: 0 });
    mockedData.updateLyricsOffset.mockResolvedValue(null);
  });

  it("keeps a first cover added while the queue and saved playback state are loading", async () => {
    const song = track("cover-edited-during-restore");
    let resolveQueue!: (queue: { tracks: PlayerTrack[] }) => void;
    mockedUser.getQueue.mockReturnValue(
      new Promise((resolve) => {
        resolveQueue = resolve;
      }),
    );
    mockedUser.getSettings.mockResolvedValue({
      settings: { player_state: JSON.stringify({ track: song }) },
    });
    const restore = restorePlayerState();
    rememberTrackCover(song.id, "new-image", Date.now());
    resolveQueue({ tracks: [song] });
    await restore;
    expect(usePlayer.getState().queue[0].cover_image_id).toBe("new-image");
    expect(usePlayer.getState().track?.cover_image_id).toBe("new-image");
  });

  it("does not restore an old queue after the user starts playback", async () => {
    let resolveQueue!: (queue: { tracks: PlayerTrack[] }) => void;
    mockedUser.getQueue.mockReturnValue(new Promise((resolve) => (resolveQueue = resolve)));

    const restore = restorePlayerState();
    usePlayer.getState().setQueue([track("new")]);
    resolveQueue({ tracks: [track("old")] });
    await restore;

    expect(usePlayer.getState().queue.map(({ id }) => id)).toEqual(["new"]);
    expect(mockedUser.getSettings).not.toHaveBeenCalled();
  });

  it("does not restore old settings after the user starts playback", async () => {
    const oldTrack = track("old");
    mockedUser.getQueue.mockResolvedValue({ tracks: [oldTrack] });
    let resolveSettings!: (data: { settings: Record<string, string> }) => void;
    mockedUser.getSettings.mockReturnValue(new Promise((resolve) => (resolveSettings = resolve)));

    const restore = restorePlayerState();
    await Promise.resolve();
    expect(mockedUser.getSettings).toHaveBeenCalledOnce();
    usePlayer.getState().setQueue([track("new")]);
    resolveSettings({ settings: { player_state: JSON.stringify({ track: oldTrack }) } });
    await restore;

    expect(usePlayer.getState().track?.id).toBe("new");
    expect(usePlayer.getState().playing).toBe(true);
  });

  describe("setQueue", () => {
    it("sets queue with start index in normal mode", () => {
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")], 1);
      const s = usePlayer.getState();
      expect(s.queue.map((t) => t.id)).toEqual(["a", "b", "c"]);
      expect(s.queueIdx).toBe(1);
      expect(s.track?.id).toBe("b");
      expect(s.playing).toBe(true);
      expect(s.position).toBe(0);
      expect(s.playEpoch).toBe(1);
    });

    it("persists to localStorage and server", () => {
      usePlayer.getState().setQueue([track("a")]);
      expect(localStorage.getItem("playerState")).toContain('"volume"');
      expect(localStorage.getItem("playerQueue")).toContain('"tracks"');
      expect(mockedUser.saveQueue).toHaveBeenCalled();
      expect(mockedUser.updateSettings).toHaveBeenCalled();
    });

    it("generates shuffle order and starts at order head in shuffle mode", () => {
      usePlayer.setState({ mode: "shuffle" });
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")]);
      const s = usePlayer.getState();
      expect(isPermutation(s.shuffleOrder, 3)).toBe(true);
      expect(s.shuffleIdx).toBe(0);
      expect(s.queueIdx).toBe(s.shuffleOrder[0]);
      expect(s.track?.id).toBe(s.queue[s.queueIdx].id);
    });

    it("clears lyrics state when switching tracks", () => {
      usePlayer.setState({ lyrics: "old", lyricsFormat: "lrc", lyricsOffset: 2 });
      usePlayer.getState().setQueue([track("a")]);
      const s = usePlayer.getState();
      expect(s.lyrics).toBe("");
      expect(s.lyricsFormat).toBe("");
      expect(s.lyricsOffset).toBe(0);
    });

    it("records playlist id", () => {
      usePlayer.getState().setQueue([track("a")], 0, "pl1");
      expect(usePlayer.getState().currentPlaylistId).toBe("pl1");
    });

    it("fetches lyrics for first track", () => {
      usePlayer.getState().setQueue([track("a")]);
      expect(mockedData.lyrics).toHaveBeenCalledWith("a");
    });
  });

  describe("play / playIndex", () => {
    it("play sets track playing and bumps epoch", () => {
      usePlayer.getState().play(track("x"));
      const s = usePlayer.getState();
      expect(s.track?.id).toBe("x");
      expect(s.playing).toBe(true);
      expect(s.position).toBe(0);
      expect(s.playEpoch).toBe(1);
      expect(mockedData.lyrics).toHaveBeenCalledWith("x");
    });

    it("playIndex ignores out-of-range indices", () => {
      usePlayer.getState().setQueue([track("a")]);
      usePlayer.getState().playIndex(5);
      expect(usePlayer.getState().track?.id).toBe("a");
    });

    it("playIndex aligns shuffle index in shuffle mode", () => {
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")]);
      usePlayer.setState({ mode: "shuffle", shuffleOrder: [1, 2, 0], shuffleIdx: 0 });
      usePlayer.getState().playIndex(2);
      const s = usePlayer.getState();
      expect(s.queueIdx).toBe(2);
      expect(s.shuffleIdx).toBe(1);
    });
  });

  describe("advanceTrack", () => {
    it("is a no-op on empty queue", () => {
      usePlayer.getState().advanceTrack();
      expect(usePlayer.getState().playEpoch).toBe(0);
    });

    it("replays current track in one mode", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      usePlayer.setState({ mode: "one" });
      usePlayer.getState().advanceTrack();
      const s = usePlayer.getState();
      expect(s.queueIdx).toBe(0);
      expect(s.track?.id).toBe("a");
      expect(s.playing).toBe(true);
      expect(s.position).toBe(0);
    });

    it("advances through shuffle order", () => {
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")]);
      usePlayer.setState({ mode: "shuffle", shuffleOrder: [2, 0, 1], shuffleIdx: 1, queueIdx: 0 });
      usePlayer.getState().advanceTrack();
      const s = usePlayer.getState();
      expect(s.shuffleIdx).toBe(2);
      expect(s.queueIdx).toBe(1);
      expect(s.track?.id).toBe("b");
    });

    it("stops at end of queue in normal mode", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      usePlayer.getState().playIndex(1);
      usePlayer.getState().advanceTrack();
      const s = usePlayer.getState();
      expect(s.playing).toBe(false);
      expect(s.queueIdx).toBe(1);
    });

    it("wraps around in all mode", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      usePlayer.setState({ mode: "all" });
      usePlayer.getState().playIndex(1);
      usePlayer.getState().advanceTrack();
      const s = usePlayer.getState();
      expect(s.queueIdx).toBe(0);
      expect(s.track?.id).toBe("a");
      expect(s.playing).toBe(true);
    });

    it("advances to next in normal mode", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      usePlayer.getState().advanceTrack();
      const s = usePlayer.getState();
      expect(s.queueIdx).toBe(1);
      expect(s.track?.id).toBe("b");
      expect(s.playing).toBe(true);
    });
  });

  describe("next / prev", () => {
    it("next wraps at end in normal mode", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      usePlayer.getState().playIndex(1);
      usePlayer.getState().next();
      const s = usePlayer.getState();
      expect(s.queueIdx).toBe(0);
      expect(s.track?.id).toBe("a");
    });

    it("next follows shuffle order", () => {
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")]);
      usePlayer.setState({ mode: "shuffle", shuffleOrder: [2, 0, 1], shuffleIdx: 1, queueIdx: 0 });
      usePlayer.getState().next();
      const s = usePlayer.getState();
      expect(s.shuffleIdx).toBe(2);
      expect(s.queueIdx).toBe(1);
      expect(s.track?.id).toBe("b");
    });

    it("prev wraps to last track", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      usePlayer.getState().prev();
      const s = usePlayer.getState();
      expect(s.queueIdx).toBe(1);
      expect(s.track?.id).toBe("b");
    });

    it("prev goes back through shuffle order", () => {
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")]);
      usePlayer.setState({ mode: "shuffle", shuffleOrder: [2, 0, 1], shuffleIdx: 1, queueIdx: 0 });
      usePlayer.getState().prev();
      const s = usePlayer.getState();
      expect(s.shuffleIdx).toBe(0);
      expect(s.queueIdx).toBe(2);
      expect(s.track?.id).toBe("c");
    });

    it("next is a no-op on empty queue", () => {
      usePlayer.getState().next();
      expect(usePlayer.getState().track).toBeNull();
    });
  });

  describe("togglePlay", () => {
    it("pauses when playing", () => {
      usePlayer.getState().setQueue([track("a")]);
      usePlayer.getState().togglePlay();
      expect(usePlayer.getState().playing).toBe(false);
    });

    it("resumes when paused with a track", () => {
      usePlayer.getState().setQueue([track("a")]);
      usePlayer.setState({ playing: false });
      usePlayer.getState().togglePlay();
      expect(usePlayer.getState().playing).toBe(true);
    });

    it("starts first queue track when nothing playing", () => {
      usePlayer.setState({ queue: [track("a"), track("b")] });
      usePlayer.getState().togglePlay();
      const s = usePlayer.getState();
      expect(s.playing).toBe(true);
      expect(s.track?.id).toBe("a");
      expect(s.queueIdx).toBe(0);
    });

    it("starts shuffle head when in shuffle mode", () => {
      usePlayer.setState({
        mode: "shuffle",
        shuffleOrder: [1, 0],
        shuffleIdx: 0,
        queue: [track("a"), track("b")],
      });
      usePlayer.getState().togglePlay();
      expect(usePlayer.getState().track?.id).toBe("b");
    });
  });

  describe("cycleMode", () => {
    it("cycles normal → all → one → shuffle → normal", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      const s = () => usePlayer.getState();
      s().cycleMode();
      expect(s().mode).toBe("all");
      s().cycleMode();
      expect(s().mode).toBe("one");
      s().cycleMode();
      expect(s().mode).toBe("shuffle");
      s().cycleMode();
      expect(s().mode).toBe("normal");
    });

    it("builds a shuffle order aligned with current position on entering shuffle", () => {
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")]);
      usePlayer.getState().playIndex(2);
      usePlayer.setState({ mode: "one" });
      usePlayer.getState().cycleMode();
      const s = usePlayer.getState();
      expect(s.mode).toBe("shuffle");
      expect(isPermutation(s.shuffleOrder, 3)).toBe(true);
      expect(s.shuffleOrder[s.shuffleIdx]).toBe(s.queueIdx);
    });

    it("clears shuffle order when leaving shuffle mode", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      usePlayer.setState({ mode: "shuffle", shuffleOrder: [1, 0], shuffleIdx: 1 });
      usePlayer.getState().cycleMode();
      const s = usePlayer.getState();
      expect(s.mode).toBe("normal");
      expect(s.shuffleOrder).toEqual([]);
      expect(s.shuffleIdx).toBe(0);
    });

    it("works with empty queue entering shuffle", () => {
      usePlayer.setState({ mode: "one" });
      usePlayer.getState().cycleMode();
      expect(usePlayer.getState().mode).toBe("shuffle");
      expect(usePlayer.getState().shuffleOrder).toEqual([]);
    });
  });

  describe("addToQueue", () => {
    it("appends new tracks", () => {
      usePlayer.getState().setQueue([track("a")]);
      usePlayer.getState().addToQueue([track("b"), track("c")]);
      expect(usePlayer.getState().queue.map((t) => t.id)).toEqual(["a", "b", "c"]);
    });

    it("deduplicates tracks already in queue", () => {
      usePlayer.getState().setQueue([track("a")]);
      usePlayer.getState().addToQueue([track("a"), track("b")]);
      expect(usePlayer.getState().queue.map((t) => t.id)).toEqual(["a", "b"]);
    });

    it("regenerates a valid shuffle order in shuffle mode", () => {
      usePlayer.setState({
        mode: "shuffle",
        shuffleOrder: [0],
        shuffleIdx: 0,
        queue: [track("a")],
      });
      usePlayer.getState().addToQueue([track("b")]);
      const s = usePlayer.getState();
      expect(isPermutation(s.shuffleOrder, 2)).toBe(true);
      expect(s.queue.map((t) => t.id)).toEqual(["a", "b"]);
    });

    it("resolves true when the server save succeeds", async () => {
      mockedUser.saveQueue.mockResolvedValue(null);
      await expect(usePlayer.getState().addToQueue([track("b")])).resolves.toBe(true);
    });

    it("resolves false when the server save fails, keeping the local queue", async () => {
      mockedUser.saveQueue.mockRejectedValue(new Error("boom"));
      await expect(usePlayer.getState().addToQueue([track("b")])).resolves.toBe(false);
      expect(usePlayer.getState().queue.map((t) => t.id)).toEqual(["b"]);
    });
  });

  describe("removeFromQueue", () => {
    it("shifts queueIdx down when removing an earlier index", () => {
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")]);
      usePlayer.getState().playIndex(2);
      usePlayer.getState().removeFromQueue(0);
      const s = usePlayer.getState();
      expect(s.queue.map((t) => t.id)).toEqual(["b", "c"]);
      expect(s.queueIdx).toBe(1);
      expect(s.track?.id).toBe("c");
    });

    it("moves to next track when removing the current one", () => {
      usePlayer.getState().setQueue([track("a"), track("b"), track("c")]);
      usePlayer.getState().playIndex(1);
      usePlayer.getState().removeFromQueue(1);
      const s = usePlayer.getState();
      expect(s.track?.id).toBe("c");
      expect(s.queueIdx).toBe(1);
      expect(s.playEpoch).toBe(3);
    });

    it("clears old lyrics and loads the replacement while ignoring a late old response", async () => {
      let completeOld!: (value: object) => void;
      mockedData.lyrics.mockImplementationOnce(
        () => new Promise((resolve) => (completeOld = resolve)),
      );
      mockedData.lyrics.mockResolvedValueOnce({
        lyrics: "next",
        format: "txt",
        lyrics_offset: 0.2,
      });
      usePlayer.setState({
        track: track("b"),
        queue: [track("a"), track("b")],
        queueIdx: 1,
        lyrics: "old",
        lyricsFormat: "lrc",
        lyricsOffset: 0.5,
      });
      const oldRequest = usePlayer.getState().fetchLyrics("b");
      usePlayer.getState().removeFromQueue(1);

      expect(usePlayer.getState()).toMatchObject({
        queueIdx: 0,
        lyrics: "",
        lyricsFormat: "",
        lyricsOffset: 0,
      });
      expect(mockedData.lyrics).toHaveBeenLastCalledWith("a");
      completeOld({ lyrics: "stale", lyrics_offset: 2 });
      await oldRequest;
      expect(usePlayer.getState()).toMatchObject({
        lyrics: "next",
        lyricsFormat: "txt",
        lyricsOffset: 0.2,
      });
    });

    it("resets state when removing the last track", () => {
      usePlayer.getState().setQueue([track("a")]);
      usePlayer.getState().removeFromQueue(0);
      const s = usePlayer.getState();
      expect(s.queue).toEqual([]);
      expect(s.track).toBeNull();
      expect(s.playing).toBe(false);
      expect(s.queueIdx).toBe(0);
    });

    it("ignores out-of-range index", () => {
      usePlayer.getState().setQueue([track("a")]);
      usePlayer.getState().removeFromQueue(3);
      expect(usePlayer.getState().queue.map((t) => t.id)).toEqual(["a"]);
    });

    it("rewrites shuffle order after removal", () => {
      usePlayer.setState({
        mode: "shuffle",
        shuffleOrder: [1, 2, 0],
        shuffleIdx: 0,
        queue: [track("a"), track("b"), track("c")],
        queueIdx: 1,
        track: track("b"),
      });
      usePlayer.getState().removeFromQueue(0);
      expect(usePlayer.getState().shuffleOrder).toEqual([0, 1]);
    });

    it("aligns the shuffle cursor after removing the current track", () => {
      usePlayer.setState({
        mode: "shuffle",
        shuffleOrder: [2, 0, 1],
        shuffleIdx: 0,
        queue: [track("a"), track("b"), track("c")],
        queueIdx: 2,
        track: track("c"),
      });
      usePlayer.getState().removeFromQueue(2);
      expect(usePlayer.getState()).toMatchObject({ track: { id: "b" }, shuffleIdx: 1 });
      usePlayer.getState().next();
      expect(usePlayer.getState().track?.id).toBe("a");
    });
  });

  describe("clearQueue", () => {
    it("resets queue and playback", () => {
      usePlayer.getState().setQueue([track("a"), track("b")]);
      usePlayer.getState().clearQueue();
      const s = usePlayer.getState();
      expect(s.queue).toEqual([]);
      expect(s.track).toBeNull();
      expect(s.playing).toBe(false);
      expect(s.currentPlaylistId).toBeNull();
      expect(s.shuffleOrder).toEqual([]);
    });
  });

  describe("lyrics", () => {
    it("fetchLyrics stores result", async () => {
      usePlayer.setState({ track: track("a") });
      mockedData.lyrics.mockResolvedValue({
        lyrics: "[00:00.00]hi",
        format: "lrc",
        lyrics_offset: 0.5,
      });
      await usePlayer.getState().fetchLyrics("a");
      const s = usePlayer.getState();
      expect(s.lyrics).toBe("[00:00.00]hi");
      expect(s.lyricsFormat).toBe("lrc");
      expect(s.lyricsOffset).toBe(0.5);
    });

    it("fetchLyrics clears state on failure", async () => {
      mockedData.lyrics.mockRejectedValue(new Error("boom"));
      usePlayer.setState({ track: track("a"), lyrics: "old", lyricsFormat: "lrc" });
      await usePlayer.getState().fetchLyrics("a");
      expect(usePlayer.getState().lyrics).toBe("");
      expect(usePlayer.getState().lyricsFormat).toBe("");
    });

    it("preserves lyrics on a failed refresh and allows retrying", async () => {
      mockedData.lyrics.mockRejectedValueOnce(new Error("offline"));
      mockedData.lyrics.mockResolvedValueOnce({ lyrics: "new", format: "lrc", lyrics_offset: 1 });
      usePlayer.setState({
        track: track("a"),
        lyrics: "old",
        lyricsFormat: "txt",
        lyricsOffset: 0.5,
      });
      await expect(usePlayer.getState().fetchLyrics("a", "refresh")).resolves.toBe("failed");
      expect(usePlayer.getState()).toMatchObject({
        lyrics: "old",
        lyricsFormat: "txt",
        lyricsOffset: 0.5,
      });
      await expect(usePlayer.getState().fetchLyrics("a", "refresh")).resolves.toBe("applied");
      expect(usePlayer.getState()).toMatchObject({
        lyrics: "new",
        lyricsFormat: "lrc",
        lyricsOffset: 1,
      });
    });

    it("applies refreshed lyrics without undoing a newer offset edit", async () => {
      usePlayer.setState({ track: track("a") });
      mockedData.lyrics.mockResolvedValueOnce({ lyrics_offset: 0.5 });
      await usePlayer.getState().fetchLyrics("a");
      let completeRefresh!: (value: object) => void;
      mockedData.lyrics.mockImplementationOnce(
        () => new Promise((resolve) => (completeRefresh = resolve)),
      );
      const refresh = usePlayer.getState().fetchLyrics("a", "refresh");
      await usePlayer.getState().adjustLyricsOffset(0.3);
      completeRefresh({ lyrics: "new", format: "lrc", lyrics_offset: 0.5 });
      await refresh;
      expect(usePlayer.getState()).toMatchObject({
        lyrics: "new",
        lyricsFormat: "lrc",
        lyricsOffset: 0.8,
      });
    });

    it("adjustLyricsOffset rounds to one decimal and persists", async () => {
      usePlayer.setState({ track: track("a") });
      mockedData.lyrics.mockResolvedValueOnce({ lyrics_offset: 0.5 });
      await usePlayer.getState().fetchLyrics("a");
      await usePlayer.getState().adjustLyricsOffset(0.3);
      expect(usePlayer.getState().lyricsOffset).toBe(0.8);
      expect(mockedData.updateLyricsOffset).toHaveBeenCalledWith("a", 0.8);
    });

    it("adjustLyricsOffset is a no-op without a track", async () => {
      await usePlayer.getState().adjustLyricsOffset(0.5);
      expect(mockedData.updateLyricsOffset).not.toHaveBeenCalled();
    });

    it("adjustLyricsOffset rolls back on server failure", async () => {
      mockedData.updateLyricsOffset.mockRejectedValue(new Error("net"));
      mockedData.lyrics.mockResolvedValue({ lyrics_offset: 0.5 });
      usePlayer.setState({ track: track("a") });
      await usePlayer.getState().fetchLyrics("a");
      await usePlayer.getState().adjustLyricsOffset(0.3);
      expect(usePlayer.getState().lyricsOffset).toBe(0.5);
      expect(usePlayer.getState().lyricsOffsetError).toBe(true);
    });

    it("skips lyrics loading without an active track", async () => {
      await expect(usePlayer.getState().fetchLyrics("a")).resolves.toBe("skipped");
      expect(mockedData.lyrics).not.toHaveBeenCalled();
    });

    it("applies the initial load after a newer refresh fails", async () => {
      let completeLoad!: (value: object) => void;
      mockedData.lyrics.mockImplementationOnce(
        () => new Promise((resolve) => (completeLoad = resolve)),
      );
      mockedData.lyrics.mockRejectedValueOnce(new Error("offline"));
      usePlayer.setState({ track: track("a") });
      const load = usePlayer.getState().fetchLyrics("a");
      await expect(usePlayer.getState().fetchLyrics("a", "refresh")).resolves.toBe("failed");
      completeLoad({ lyrics: "initial", lyrics_offset: 0.5 });
      await expect(load).resolves.toBe("applied");
      expect(usePlayer.getState().lyrics).toBe("initial");
    });

    it("ignores an older refresh after a newer refresh fails", async () => {
      let completeRefresh!: (value: object) => void;
      mockedData.lyrics.mockImplementationOnce(
        () => new Promise((resolve) => (completeRefresh = resolve)),
      );
      mockedData.lyrics.mockRejectedValueOnce(new Error("offline"));
      usePlayer.setState({ track: track("a"), lyrics: "existing" });
      const older = usePlayer.getState().fetchLyrics("a", "refresh");
      await expect(usePlayer.getState().fetchLyrics("a", "refresh")).resolves.toBe("failed");
      completeRefresh({ lyrics: "stale" });
      await expect(older).resolves.toBe("skipped");
      expect(usePlayer.getState().lyrics).toBe("existing");
    });

    it("keeps applied lyrics when a later same-track load fails", async () => {
      usePlayer.setState({ track: track("a") });
      mockedData.lyrics.mockResolvedValueOnce({ lyrics: "updated", lyrics_offset: 0.5 });
      await usePlayer.getState().fetchLyrics("a", "refresh");
      mockedData.lyrics.mockRejectedValueOnce(new Error("offline"));
      usePlayer.getState().play(track("a"));
      await Promise.resolve();
      expect(usePlayer.getState().lyrics).toBe("updated");
    });

    it("does not submit an offset adjustment before the first load", async () => {
      let completeLoad!: (value: object) => void;
      mockedData.lyrics.mockImplementationOnce(
        () => new Promise((resolve) => (completeLoad = resolve)),
      );
      usePlayer.setState({ track: track("a") });
      const load = usePlayer.getState().fetchLyrics("a");
      await usePlayer.getState().adjustLyricsOffset(0.1);
      expect(mockedData.updateLyricsOffset).not.toHaveBeenCalled();
      completeLoad({ lyrics: "initial", lyrics_offset: 0.5 });
      await expect(load).resolves.toBe("applied");
      expect(usePlayer.getState().lyricsOffset).toBe(0.5);
    });

    it("serializes offset writes, restores pending edits when switching back and rolls back both failures", async () => {
      let failFirst!: (error: Error) => void;
      mockedData.lyrics.mockResolvedValue({ lyrics_offset: 0.5 });
      mockedData.updateLyricsOffset.mockImplementationOnce(
        () => new Promise((_, reject) => (failFirst = reject)),
      );
      mockedData.updateLyricsOffset.mockRejectedValueOnce(new Error("offline"));
      usePlayer.setState({ track: track("a") });
      await usePlayer.getState().fetchLyrics("a");
      const writing = usePlayer.getState().adjustLyricsOffset(0.1);
      await usePlayer.getState().adjustLyricsOffset(0.1);
      expect(mockedData.updateLyricsOffset.mock.calls).toEqual([["a", 0.6]]);
      usePlayer.setState({ track: track("b"), lyricsOffset: 0 });
      usePlayer.setState({ track: track("a"), lyricsOffset: 0 });
      await usePlayer.getState().fetchLyrics("a");
      expect(usePlayer.getState().lyricsOffset).toBe(0.7);
      failFirst(new Error("offline"));
      await writing;
      expect(mockedData.updateLyricsOffset.mock.calls).toEqual([
        ["a", 0.6],
        ["a", 0.7],
      ]);
      expect(usePlayer.getState().lyricsOffset).toBe(0.5);
    });
  });

  describe("volume / position", () => {
    it("setVolume persists state", () => {
      usePlayer.getState().setVolume(0.3);
      expect(usePlayer.getState().volume).toBe(0.3);
      expect(mockedUser.updateSettings).toHaveBeenCalled();
    });

    it("setPosition updates position without persistence", () => {
      usePlayer.getState().setPosition(42);
      expect(usePlayer.getState().position).toBe(42);
      expect(mockedUser.updateSettings).not.toHaveBeenCalled();
    });
  });
});
