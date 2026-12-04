import { create } from "zustand";
import { api } from "../api/client";

// Keep in sync with maxPlaylistCreationTracks in the create API.
export const PLAYLIST_CREATION_BATCH_SIZE = 500;

let listVersion = 0;
let pendingLoad: Promise<boolean> | undefined;

export interface Playlist {
  id: string;
  name: string;
  track_ids?: string[];
  is_public?: boolean;
  created_at?: string;
}

interface PlaylistsState {
  list: Playlist[];
  loading: boolean;
  loaded: boolean;
  // These never reject; they report failure via their return value so callers
  // can react without try/catch and without unhandled rejections.
  load: (force?: boolean) => Promise<boolean>;
  create: (name: string, trackIds?: string[]) => Promise<Playlist | null>;
  addCreationTracks: (playlist: Playlist, trackIds: string[]) => Promise<Playlist | null>;
  remove: (id: string) => Promise<boolean>;
}

export const usePlaylists = create<PlaylistsState>((set, get) => ({
  list: [],
  loading: false,
  loaded: false,

  load: (force = false) => {
    if (pendingLoad) {
      return force ? pendingLoad.then(() => get().load(true)) : pendingLoad;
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
    let res;
    try {
      res = await api.user.createPlaylist(name, trackIds);
      if (typeof res?.id !== "string" || !res.id.trim()) return null;
    } catch (err) {
      console.warn("[playlists] create failed", err);
      return null;
    }
    const playlist: Playlist = {
      id: res.id,
      name,
      track_ids: [...new Set(trackIds)],
      is_public: false,
      created_at: new Date().toISOString(),
    };
    listVersion++;
    // A concurrent GET may already have observed this playlist. Keep its
    // server-provided metadata and position in the list in that case.
    const existing = get().list.find((p) => p.id === playlist.id);
    if (existing) return existing;
    set((s) => ({ list: [...s.list, playlist] }));
    return playlist;
  },

  addCreationTracks: async (playlist, trackIds) => {
    try {
      await api.user.addPlaylistCreationTracks(playlist.id, trackIds);
    } catch (err) {
      console.warn("[playlists] creation batch failed", err);
      return null;
    }
    const merge = (current: Playlist) => ({
      ...current,
      track_ids: [...new Set([...(current.track_ids ?? []), ...trackIds])],
    });
    listVersion++;
    const current = get().list.find((p) => p.id === playlist.id);
    const updated = merge(current ?? playlist);
    if (current) {
      set((s) => ({ list: s.list.map((p) => (p.id === playlist.id ? updated : p)) }));
    }
    return updated;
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
