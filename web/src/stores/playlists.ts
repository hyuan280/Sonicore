import { create } from "zustand";
import { api } from "../api/client";
import { ERROR_CODES } from "../i18n/errorCodes";

let listVersion = 0;
let pendingLoad: Promise<boolean> | undefined;

export interface Playlist {
  id: string;
  name: string;
  track_ids?: string[];
  track_count?: number;
  is_public?: boolean;
  created_at?: string;
}

export type PlaylistCreationError = "failed" | "duplicate" | "tooLarge" | "tracksUnavailable";
export type PlaylistCreationResult =
  { playlist: Playlist; error?: never } | { playlist?: never; error: PlaylistCreationError };

interface PlaylistsState {
  list: Playlist[];
  loading: boolean;
  loaded: boolean;
  // These never reject; they report failure via their return value so callers
  // can react without try/catch and without unhandled rejections.
  load: (force?: boolean, reusePending?: boolean) => Promise<boolean>;
  create: (name: string, trackIds?: string[]) => Promise<PlaylistCreationResult>;
  remove: (id: string) => Promise<boolean>;
}

export const usePlaylists = create<PlaylistsState>((set, get) => ({
  list: [],
  loading: false,
  loaded: false,

  load: (force = false, reusePending = false) => {
    if (pendingLoad) {
      return force && !reusePending ? pendingLoad.then(() => get().load(true)) : pendingLoad;
    }
    if (get().loaded && !force) return Promise.resolve(true);
    pendingLoad = Promise.resolve().then(async () => {
      try {
        // A GET started before a confirmed write may return an old snapshot.
        let version: number;
        let items: Playlist[];
        do {
          version = listVersion;
          const data = await api.user.playlists();
          items = data.items || [];
        } while (version !== listVersion);
        set({ list: items, loaded: true });
        return true;
      } catch {
        return false;
      } finally {
        pendingLoad = undefined;
        set({ loading: false });
      }
    });
    set({ loading: true });
    return pendingLoad;
  },

  create: async (name, trackIds) => {
    let playlist: Playlist;
    try {
      const res = await api.user.createPlaylist(name, trackIds && [...new Set(trackIds)]);
      if (
        typeof res?.id !== "string" ||
        !res.id.trim() ||
        typeof res.name !== "string" ||
        !Array.isArray(res.track_ids)
      ) {
        throw new Error("Invalid playlist creation response");
      }
      playlist = {
        id: res.id,
        name: res.name,
        track_ids: res.track_ids,
        is_public: res.is_public,
        created_at: res.created_at,
        track_count: res.track_count,
      };
    } catch (err) {
      const code = err instanceof Error && "code" in err ? err.code : undefined;
      if (code === ERROR_CODES.TRACK_NOT_FOUND) return { error: "tracksUnavailable" };
      if (err instanceof Error && "status" in err && err.status === 413)
        return { error: "tooLarge" };
      // A lost response can follow a successful commit. Keep the cache stale
      // if the refresh also fails, so ordinary loads will try again.
      listVersion++;
      set({ loaded: false });
      void get().load(true);
      if (code === ERROR_CODES.PLAYLIST_NAME_EXISTS) return { error: "duplicate" };
      console.warn("[playlists] create failed", err);
      return { error: "failed" };
    }
    listVersion++;
    // A concurrent GET may already have observed this playlist. Keep its
    // server-provided metadata and position in the list in that case.
    const existing = get().list.find((p) => p.id === playlist.id);
    if (existing) return { playlist: existing };
    set((s) => ({ list: [...s.list, playlist] }));
    return { playlist };
  },

  remove: async (id) => {
    try {
      await api.user.deletePlaylist(id);
    } catch (err) {
      console.warn("[playlists] remove failed", err);
      return false;
    }
    listVersion++;
    set((s) => ({ list: s.list.filter((p) => p.id !== id) }));
    return true;
  },
}));
