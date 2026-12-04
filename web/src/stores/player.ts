import { create } from "zustand";
import { api } from "../api/client";
import { rememberCoverRevision } from "../lib/utils";
import { getLoginSession } from "../api/loginSession";

export interface PlayerTrack {
  id: string;
  title: string;
  album?: string;
  album_id?: string;
  duration: number;
  suffix: string;
  cover_image_id?: string;
  coverRevision?: number;
  track?: number;
  disc_number?: number;
  artists?: { artist_id: string; name: string; role: string }[];
  albums?: {
    id: string;
    title?: string;
    track?: number;
    disc_number?: number;
    cover_image_id?: string;
  }[];
  version?: number;
  version_label?: string;
  versions?: {
    id: string;
    version: number;
    version_label: string;
    suffix: string;
    bit_rate: number;
    duration: number;
    library_id: string;
  }[];
}

interface PlayerState {
  track: PlayerTrack | null;
  queue: PlayerTrack[];
  queueIdx: number;
  shuffleOrder: number[];
  shuffleIdx: number;
  playing: boolean;
  position: number;
  volume: number;
  mode: "normal" | "all" | "one" | "shuffle";
  playEpoch: number;
  // User commands invalidate pending queue replacements; automatic advance does not.
  playbackIntent: number;
  currentPlaylistId: string | null;
  lyrics: string;
  lyricsFormat: string;
  lyricsOffset: number;
  lyricsOffsetReady: boolean;
  lyricsOffsetError: boolean;

  setQueue: (tracks: PlayerTrack[], startIdx?: number, playlistId?: string) => void;
  beginPlaybackIntent: () => number;
  play: (track: PlayerTrack) => void;
  playIndex: (idx: number) => void;
  advanceTrack: () => void;
  next: () => void;
  prev: () => void;
  setPosition: (pos: number) => void;
  setVolume: (v: number) => void;
  setPlaying: (p: boolean) => void;
  togglePlay: () => void;
  cycleMode: () => void;
  addToQueue: (tracks: PlayerTrack[]) => Promise<boolean>;
  removeFromQueue: (index: number) => void;
  clearQueue: () => void;
  setCurrentPlaylistId: (id: string | null) => void;
  fetchLyrics: (
    trackId: string,
    mode?: "load" | "refresh",
  ) => Promise<"applied" | "failed" | "skipped">;
  adjustLyricsOffset: (delta: number) => void;
}

function shuffleArray<T>(arr: T[]): T[] {
  const a = [...arr];
  for (let i = a.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1));
    [a[i], a[j]] = [a[j], a[i]];
  }
  return a;
}

const SYNC_KEY = "player_state";
export type PlayerTrackQueueMode = PlayerState["mode"];

type CoverEdit = { cover_image_id: string; coverRevision: number };
const coverEdits = new Map<string, CoverEdit>();

export function rememberTrackCover(id: string, imageId: string, revision: number) {
  coverEdits.set(id, { cover_image_id: imageId, coverRevision: revision });
  rememberCoverRevision(imageId, revision);
}

function serializeTrack(t: PlayerTrack) {
  return {
    id: t.id,
    title: t.title,
    duration: t.duration,
    suffix: t.suffix,
    cover_image_id: t.cover_image_id,
    coverRevision: t.coverRevision,
    artists: t.artists,
    albums: t.albums,
    version: t.version,
    version_label: t.version_label,
    versions: t.versions,
  };
}

function unserializeTrack(t: PlayerTrack): PlayerTrack {
  return {
    id: t.id,
    title: t.title,
    duration: t.duration,
    suffix: t.suffix,
    cover_image_id: t.cover_image_id,
    coverRevision: t.coverRevision,
    artists: t.artists,
    albums: t.albums,
    version: t.version ?? 0,
    version_label: t.version_label ?? "",
    versions: t.versions,
  };
}

export function savePlayerState() {
  try {
    const s = usePlayer.getState();
    const data: any = {};
    data.track = s.track ? serializeTrack(s.track) : null;
    data.volume = s.volume;
    data.playing = s.playing;
    data.position = s.position;
    data.mode = s.mode;
    data.currentPlaylistId = s.currentPlaylistId;
    localStorage.setItem("playerState", JSON.stringify(data));
    api.user.updateSettings({ [SYNC_KEY]: JSON.stringify(data) }).catch(() => {});
  } catch {}
}

// saveLocalQueue updates only the local fallback snapshot.
export function saveLocalQueue() {
  const s = usePlayer.getState();
  try {
    localStorage.setItem(
      "playerQueue",
      JSON.stringify({
        tracks: s.queue.map(serializeTrack),
        queueIdx: s.queueIdx,
        shuffleOrder: s.shuffleOrder,
        shuffleIdx: s.shuffleIdx,
        mode: s.mode,
      }),
    );
  } catch {}
}

// saveQueue persists locally and returns whether server synchronization succeeded.
export async function saveQueue(): Promise<boolean> {
  const s = usePlayer.getState();
  saveLocalQueue();
  try {
    await api.user.saveQueue({
      track_ids: s.queue.map((t) => t.id),
      queue_idx: s.queueIdx,
      shuffle_order: s.shuffleOrder,
      shuffle_idx: s.shuffleIdx,
      mode: s.mode,
    });
    return true;
  } catch {
    return false;
  }
}

export async function restorePlayerState() {
  const session = getLoginSession();
  const { playbackIntent, playEpoch } = usePlayer.getState();
  const canRestore = () => {
    const state = usePlayer.getState();
    return (
      getLoginSession() === session &&
      state.playbackIntent === playbackIntent &&
      state.playEpoch === playEpoch
    );
  };
  // Fast path: restore from localStorage for instant display
  try {
    const local = localStorage.getItem("playerState");
    if (local) {
      const data = JSON.parse(local);
      usePlayer.setState({
        track: data.track || null,
        volume: data.volume ?? 0.8,
        playing: false, // browser blocks autoplay
        position: data.position ?? 0,
        currentPlaylistId: data.currentPlaylistId ?? null,
      });
    }
    const localQueue = localStorage.getItem("playerQueue");
    if (localQueue) {
      const q = JSON.parse(localQueue);
      usePlayer.setState({
        queue: (q.tracks || []).map(unserializeTrack),
        queueIdx: q.queueIdx || 0,
        shuffleOrder: q.shuffleOrder || [],
        shuffleIdx: q.shuffleIdx || 0,
        mode: q.mode || "normal",
      });
    }
  } catch {}

  // Authoritative: load from server
  try {
    const queueRequestTime = Date.now();
    const queueRes = await api.user.getQueue();
    if (!canRestore()) return;
    if (queueRes && queueRes.tracks) {
      const localTracks = new Map(usePlayer.getState().queue.map((track) => [track.id, track]));
      usePlayer.setState({
        queue: queueRes.tracks.map((raw) => {
          const track = unserializeTrack(raw);
          const local = localTracks.get(track.id);
          const edit = coverEdits.get(track.id);
          if (edit && edit.coverRevision >= queueRequestTime) return { ...track, ...edit };
          if (track.coverRevision === undefined && local?.cover_image_id === track.cover_image_id) {
            track.coverRevision = local?.coverRevision;
          }
          return track;
        }),
        queueIdx: queueRes.queue_idx || 0,
        shuffleOrder: queueRes.shuffle_order || [],
        shuffleIdx: queueRes.shuffle_idx || 0,
        mode: queueRes.mode || "normal",
      });
    }

    const res: any = await api.user.getSettings();
    if (!canRestore()) return;
    const raw = res?.settings?.[SYNC_KEY];
    if (raw) {
      const data = JSON.parse(raw);
      const track: PlayerTrack | null = data.track || data.lastTrack || null;
      const state = usePlayer.getState();
      const authoritative = track && state.queue.find((item) => item.id === track.id);
      const local = track && state.track?.id === track.id ? state.track : null;
      let latest = authoritative || null;
      if (
        local &&
        (local.coverRevision ?? 0) > Math.max(latest?.coverRevision ?? 0, track?.coverRevision ?? 0)
      ) {
        latest = local;
      }
      const remembered = track && coverEdits.get(track.id);
      const edit = remembered && remembered.coverRevision >= queueRequestTime ? remembered : null;
      usePlayer.setState({
        track: track && {
          ...track,
          ...(latest && {
            cover_image_id: latest.cover_image_id,
            coverRevision: latest.coverRevision,
          }),
          ...edit,
        },
        volume: data.volume ?? 0.8,
        playing: false, // browser blocks autoplay
        position: data.position ?? 0,
        currentPlaylistId: data.currentPlaylistId ?? null,
      });
    }
  } catch {}

  if (!canRestore()) return;
  const st = usePlayer.getState();
  if (st.track) {
    st.fetchLyrics(st.track.id);
  }
}

let lyricsRequest = 0;
let appliedLyricsRequest = 0;
let appliedLyricsGeneration = -1;
let latestLyricsRefresh = 0;
let lyricsTrackGeneration = 0;
type OffsetState = {
  session: string | null;
  confirmed?: number;
  desired?: number;
  revision: number;
  writesSettled: number;
  saving: boolean;
};
const offsetByTrack = new Map<string, OffsetState>();

function offsetState(trackId: string): OffsetState {
  const session = getLoginSession();
  let state = offsetByTrack.get(trackId);
  if (!state || state.session !== session) {
    state = { session, revision: 0, writesSettled: 0, saving: false };
    offsetByTrack.set(trackId, state);
  }
  return state;
}

function clearLyricsOnSwitch(currentId: string | undefined, nextId: string | undefined) {
  if (currentId === nextId) return {};
  return { lyrics: "", lyricsFormat: "", lyricsOffset: 0 };
}

export const usePlayer = create<PlayerState>((set, get) => ({
  track: null,
  queue: [],
  queueIdx: 0,
  shuffleOrder: [],
  shuffleIdx: 0,
  playing: false,
  position: 0,
  volume: 0.8,
  mode: "normal",
  playEpoch: 0,
  playbackIntent: 0,
  currentPlaylistId: null,
  lyrics: "",
  lyricsFormat: "",
  lyricsOffset: 0,
  lyricsOffsetReady: false,
  lyricsOffsetError: false,

  beginPlaybackIntent: () => {
    const intent = get().playbackIntent + 1;
    set({ playbackIntent: intent });
    return intent;
  },

  setQueue: (tracks, startIdx = 0, playlistId) => {
    const { mode } = get();
    const update: Partial<PlayerState> = {
      queue: [...tracks],
      playing: true,
      position: 0,
      playEpoch: get().playEpoch + 1,
      playbackIntent: get().playbackIntent + 1,
      currentPlaylistId: playlistId ?? null,
    };

    if (mode === "shuffle") {
      const order = shuffleArray([...Array(tracks.length).keys()]);
      update.shuffleOrder = order;
      update.shuffleIdx = 0;
      update.queueIdx = order[0];
      update.track = tracks[order[0]] || null;
    } else {
      update.queueIdx = startIdx;
      update.track = tracks[startIdx] || null;
    }

    set({ ...update, ...clearLyricsOnSwitch(get().track?.id, update.track?.id) });
    savePlayerState();
    saveQueue();

    const firstTrack = update.track;
    if (firstTrack) {
      get().fetchLyrics(firstTrack.id);
    }
  },

  play: (track) => {
    set({
      track,
      playing: true,
      position: 0,
      ...clearLyricsOnSwitch(get().track?.id, track.id),
      playEpoch: get().playEpoch + 1,
      playbackIntent: get().playbackIntent + 1,
    });
    savePlayerState();
    get().fetchLyrics(track.id);
  },

  playIndex: (idx) => {
    const { queue, mode, shuffleOrder } = get();
    if (idx < 0 || idx >= queue.length) return;
    const track = queue[idx];
    const update: Partial<PlayerState> = {
      queueIdx: idx,
      track,
      playing: true,
      position: 0,
      ...clearLyricsOnSwitch(get().track?.id, track.id),
      playEpoch: get().playEpoch + 1,
      playbackIntent: get().playbackIntent + 1,
    };
    if (mode === "shuffle" && shuffleOrder.length > 0) {
      const pos = shuffleOrder.indexOf(idx);
      update.shuffleIdx = pos >= 0 ? pos : shuffleOrder.length - 1;
    }
    set(update);
    savePlayerState();
    saveQueue();
    get().fetchLyrics(track.id);
  },

  advanceTrack: () => {
    const { mode, queue, queueIdx, shuffleOrder, shuffleIdx } = get();
    if (queue.length === 0) return;

    if (mode === "one") {
      set({ playing: true, position: 0, playEpoch: get().playEpoch + 1 });
      savePlayerState();
      return;
    }

    if (mode === "shuffle" && shuffleOrder.length > 0) {
      const nextSi = (shuffleIdx + 1) % shuffleOrder.length;
      const nextQi = shuffleOrder[nextSi];
      const track = queue[nextQi];
      set({
        shuffleIdx: nextSi,
        queueIdx: nextQi,
        track,
        playing: true,
        position: 0,
        ...clearLyricsOnSwitch(get().track?.id, track.id),
        playEpoch: get().playEpoch + 1,
      });
      savePlayerState();
      saveQueue();
      get().fetchLyrics(track.id);
      return;
    }

    if (mode === "normal") {
      if (queueIdx >= queue.length - 1) {
        set({ playing: false, position: 0 });
        savePlayerState();
        return;
      }
      const nextIdx = queueIdx + 1;
      const track = queue[nextIdx];
      set({
        queueIdx: nextIdx,
        track,
        playing: true,
        position: 0,
        ...clearLyricsOnSwitch(get().track?.id, track.id),
        playEpoch: get().playEpoch + 1,
      });
      savePlayerState();
      saveQueue();
      get().fetchLyrics(track.id);
      return;
    }

    const nextIdx = (queueIdx + 1) % queue.length;
    const track = queue[nextIdx];
    set({
      queueIdx: nextIdx,
      track,
      playing: true,
      position: 0,
      ...clearLyricsOnSwitch(get().track?.id, track.id),
      playEpoch: get().playEpoch + 1,
    });
    savePlayerState();
    saveQueue();
    get().fetchLyrics(track.id);
  },

  next: () => {
    const { mode, queue, queueIdx, shuffleOrder, shuffleIdx } = get();
    if (queue.length === 0) return;
    get().beginPlaybackIntent();

    if (mode === "shuffle" && shuffleOrder.length > 0) {
      const nextSi = (shuffleIdx + 1) % shuffleOrder.length;
      const nextQi = shuffleOrder[nextSi];
      const track = queue[nextQi];
      set({
        shuffleIdx: nextSi,
        queueIdx: nextQi,
        track,
        playing: true,
        position: 0,
        ...clearLyricsOnSwitch(get().track?.id, track.id),
        playEpoch: get().playEpoch + 1,
      });
      savePlayerState();
      saveQueue();
      get().fetchLyrics(track.id);
      return;
    }

    const nextIdx = (queueIdx + 1) % queue.length;
    const track = queue[nextIdx];
    set({
      queueIdx: nextIdx,
      track,
      playing: true,
      position: 0,
      ...clearLyricsOnSwitch(get().track?.id, track.id),
      playEpoch: get().playEpoch + 1,
    });
    savePlayerState();
    saveQueue();
    get().fetchLyrics(track.id);
  },

  prev: () => {
    const { mode, queue, queueIdx, shuffleOrder, shuffleIdx } = get();
    if (queue.length === 0) return;
    get().beginPlaybackIntent();

    if (mode === "shuffle" && shuffleOrder.length > 0) {
      const prevSi = (shuffleIdx - 1 + shuffleOrder.length) % shuffleOrder.length;
      const prevQi = shuffleOrder[prevSi];
      const track = queue[prevQi];
      set({
        shuffleIdx: prevSi,
        queueIdx: prevQi,
        track,
        playing: true,
        position: 0,
        ...clearLyricsOnSwitch(get().track?.id, track.id),
        playEpoch: get().playEpoch + 1,
      });
      savePlayerState();
      saveQueue();
      get().fetchLyrics(track.id);
      return;
    }

    const prevIdx = (queueIdx - 1 + queue.length) % queue.length;
    const track = queue[prevIdx];
    set({
      queueIdx: prevIdx,
      track,
      playing: true,
      position: 0,
      ...clearLyricsOnSwitch(get().track?.id, track.id),
      playEpoch: get().playEpoch + 1,
    });
    savePlayerState();
    saveQueue();
    get().fetchLyrics(track.id);
  },

  setPosition: (pos) => set({ position: pos }),
  setVolume: (v) => {
    set({ volume: v });
    savePlayerState();
  },
  setPlaying: (p) => {
    set({ playing: p });
  },
  togglePlay: () => {
    get().beginPlaybackIntent();
    const s = get();
    if (s.playing) {
      set({ playing: false });
      savePlayerState();
      return;
    }
    if (s.track) {
      set({ playing: true });
      savePlayerState();
      return;
    }
    if (s.queue.length > 0) {
      const { mode } = s;
      const idx = mode === "shuffle" && s.shuffleOrder.length > 0 ? s.shuffleOrder[0] : 0;
      const track = s.queue[idx] || null;
      set({
        queueIdx: idx,
        shuffleIdx: 0,
        track,
        playing: true,
        position: 0,
        lyrics: "",
        lyricsFormat: "",
        playEpoch: get().playEpoch + 1,
      });
      savePlayerState();
      saveQueue();
      if (track) get().fetchLyrics(track.id);
    }
  },

  cycleMode: () => {
    const order: ("normal" | "all" | "one" | "shuffle")[] = ["normal", "all", "one", "shuffle"];
    const { mode, queue, queueIdx } = get();
    const current = order.indexOf(mode);
    const nextMode = order[(current + 1) % 4];
    const update: any = { mode: nextMode };

    if (nextMode === "shuffle") {
      if (queue.length === 0) {
        set(update);
        savePlayerState();
        saveQueue();
        return;
      }
      const indices = [...Array(queue.length).keys()];
      const shuffled = shuffleArray(indices);
      const pos = shuffled.indexOf(queueIdx);
      update.shuffleOrder = shuffled;
      update.shuffleIdx = pos >= 0 ? pos : 0;
    } else if (mode === "shuffle") {
      update.shuffleOrder = [];
      update.shuffleIdx = 0;
    }

    set(update);
    savePlayerState();
    saveQueue();
  },

  addToQueue: (tracks) => {
    const { queue, mode, shuffleOrder, shuffleIdx, track } = get();
    const existingIds = new Set(queue.map((t) => t.id));
    const newQueue = [...queue, ...tracks.filter((t) => !existingIds.has(t.id))];
    const update: Partial<PlayerState> = {
      queue: newQueue,
      playbackIntent: get().playbackIntent + 1,
    };

    if (mode === "shuffle") {
      const newIndices = [...Array(newQueue.length).keys()];
      const shuffled = shuffleArray(newIndices);
      if (track) {
        const curQi = newQueue.findIndex((t) => t.id === track.id);
        if (curQi >= 0) {
          const pos = shuffled.indexOf(curQi);
          if (pos >= 0 && pos !== shuffleIdx) {
            [shuffled[shuffleIdx], shuffled[pos]] = [shuffled[pos], shuffled[shuffleIdx]];
          }
        }
      }
      update.shuffleOrder = shuffled;
      update.shuffleIdx = shuffleIdx < shuffled.length ? shuffleIdx : 0;
    }

    set(update);
    return saveQueue();
  },

  removeFromQueue: (index) => {
    const { queue, queueIdx, mode, shuffleOrder, shuffleIdx, track, playing, playEpoch } = get();
    if (index < 0 || index >= queue.length) return;
    const newQueue = queue.filter((_, i) => i !== index);
    let newIdx = queueIdx;
    if (index < queueIdx) newIdx--;
    const isCurrent = index === queueIdx;
    const isShuffle = mode === "shuffle";
    const update: Partial<PlayerState> & { queueIdx: number } = {
      queue: newQueue,
      queueIdx: newIdx,
      playbackIntent: get().playbackIntent + 1,
    };

    if (newQueue.length === 0) {
      update.track = null;
      update.playing = false;
      update.queueIdx = 0;
      update.lyrics = "";
      update.lyricsFormat = "";
      update.lyricsOffset = 0;
    } else if (isCurrent) {
      update.queueIdx = Math.min(newIdx, newQueue.length - 1);
      update.track = newQueue[update.queueIdx];
      update.position = 0;
      update.playEpoch = playEpoch + 1;
      if (playing) update.playing = true;
    }

    if (isShuffle && shuffleOrder.length > 0) {
      update.shuffleOrder = shuffleOrder
        .filter((i) => i !== index)
        .map((i) => (i > index ? i - 1 : i));
      const currentPosition = update.shuffleOrder.indexOf(update.queueIdx);
      update.shuffleIdx = Math.max(0, currentPosition);
    }
    const switchedTrack = update.track && update.track.id !== track?.id ? update.track : null;
    if (switchedTrack) {
      update.lyrics = "";
      update.lyricsFormat = "";
      update.lyricsOffset = 0;
    }
    set(update);
    if (switchedTrack) void get().fetchLyrics(switchedTrack.id);
    saveQueue();
    savePlayerState();
  },

  clearQueue: () => {
    set({
      playbackIntent: get().playbackIntent + 1,
      queue: [],
      queueIdx: 0,
      shuffleOrder: [],
      shuffleIdx: 0,
      track: null,
      playing: false,
      position: 0,
      currentPlaylistId: null,
      lyrics: "",
      lyricsFormat: "",
      lyricsOffset: 0,
    });
    savePlayerState();
    saveQueue();
  },

  setCurrentPlaylistId: (id) => set({ currentPlaylistId: id }),

  fetchLyrics: async (trackId, mode = "load") => {
    if (!trackId || get().track?.id !== trackId) return "skipped";
    const request = ++lyricsRequest;
    const generation = lyricsTrackGeneration;
    if (mode === "refresh") latestLyricsRefresh = request;
    const offset = offsetState(trackId);
    const settled = offset.writesSettled;
    const currentOffset = offset.desired ?? offset.confirmed;
    if (currentOffset !== undefined) set({ lyricsOffset: currentOffset, lyricsOffsetReady: true });
    const isCurrent = () =>
      generation === lyricsTrackGeneration &&
      offset.session === getLoginSession() &&
      request > appliedLyricsRequest &&
      (mode !== "refresh" || request === latestLyricsRefresh);
    try {
      const res = await api.data.lyrics(trackId);
      if (!isCurrent()) return "skipped";
      appliedLyricsRequest = request;
      appliedLyricsGeneration = generation;
      if (settled === offset.writesSettled) offset.confirmed = res.lyrics_offset ?? 0;
      const currentOffset = offset.desired ?? offset.confirmed;
      set({
        lyrics: res.lyrics || "",
        lyricsFormat: res.format || "",
        ...(currentOffset !== undefined
          ? { lyricsOffset: currentOffset, lyricsOffsetReady: true }
          : {}),
      });
      return "applied";
    } catch {
      if (!isCurrent()) return "skipped";
      if (mode === "load" && appliedLyricsGeneration !== generation)
        set({ lyrics: "", lyricsFormat: "" });
      return "failed";
    }
  },

  adjustLyricsOffset: async (delta) => {
    const { track, lyricsOffsetReady } = get();
    if (!track) return;
    const offset = offsetState(track.id);
    const base = offset.desired ?? offset.confirmed;
    if (!lyricsOffsetReady || base === undefined) return;
    const session = getLoginSession();
    offset.desired = Math.round((base + delta) * 10) / 10;
    offset.revision++;
    set({ lyricsOffset: offset.desired, lyricsOffsetError: false });
    if (offset.saving) return;

    offset.saving = true;
    while (offset.desired !== undefined && getLoginSession() === session) {
      const revision = offset.revision;
      const value: number = offset.desired;
      let saved = false;
      try {
        await api.data.updateLyricsOffset(track.id, value);
        offset.confirmed = value;
        offset.writesSettled++;
        saved = true;
      } catch {
        // A failed edit must never become the rollback baseline.
      }
      if (getLoginSession() !== session) break;
      if (revision !== offset.revision) continue;
      offset.desired = undefined;
      if (get().track?.id === track.id) {
        set({ lyricsOffset: offset.confirmed ?? 0, lyricsOffsetError: !saved });
      }
    }
    offset.saving = false;
    if (
      offsetByTrack.get(track.id) === offset &&
      (get().track?.id !== track.id || getLoginSession() !== session)
    ) {
      offsetByTrack.delete(track.id);
    }
  },
}));

usePlayer.subscribe((state, previous) => {
  if (state.track?.id === previous.track?.id) return;
  lyricsTrackGeneration++;
  const previousId = previous.track?.id;
  if (previousId && !offsetByTrack.get(previousId)?.saving) offsetByTrack.delete(previousId);
  const pending = state.track && offsetByTrack.get(state.track.id);
  const visibleOffset =
    pending && pending.session === getLoginSession()
      ? (pending.desired ?? pending.confirmed)
      : undefined;
  usePlayer.setState({
    lyricsOffsetReady: visibleOffset !== undefined,
    lyricsOffsetError: false,
    ...(visibleOffset !== undefined ? { lyricsOffset: visibleOffset } : {}),
  });
});
