import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { api } from "../api/client";
import { usePlayer } from "../stores/player";
import { Plus, Heart, ListPlus, FileMusic, Loader2 } from "lucide-react";
import type { Playlist } from "../stores/playlists";
import { PlaylistPicker } from "./PlaylistPicker";
import { InlineError } from "./ui/inline-error";
import { useInlineError } from "../hooks/useInlineError";
import { usePlaylistPanel } from "../hooks/usePlaylistPanel";

interface Props {
  trackId: string;
  onDone?: () => void;
}

export function AddBtn(props: Props) {
  return <TrackPlaylistButton key={props.trackId} {...props} />;
}

function TrackPlaylistButton({ trackId, onDone }: Props) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [loading, setLoading] = useState(false);
  const { error, setError, anchorRef: ref } = useInlineError();
  const [playlists, setPlaylists] = useState<{ id: string; name: string; has: boolean }[]>([]);
  const popupVersion = useRef(0);
  const createdDuringLoad = useRef<Map<string, Playlist> | null>(null);
  const addedDuringLoad = useRef<Set<string> | null>(null);
  const panel = usePlaylistPanel(ref, open, true);

  const close = () => {
    popupVersion.current++;
    setOpen(false);
  };

  // Load first, open only on success: a failure shows the error bubble without
  // ever flashing an empty "no playlists" dropdown.
  const toggle = async (e: React.MouseEvent) => {
    e.stopPropagation();
    if (open) {
      close();
      return;
    }
    setError(null);
    setLoading(true);
    const created = new Map<string, Playlist>();
    createdDuringLoad.current = created;
    const added = new Set<string>();
    addedDuringLoad.current = added;
    try {
      const d = await api.user.playlists();
      const all = new Map<string, Playlist>((d.items || []).map((p: Playlist) => [p.id, p]));
      for (const [id, playlist] of created) {
        if (!all.has(id)) all.set(id, playlist);
      }
      setPlaylists(
        Array.from(all.values(), (p) => ({
          id: p.id,
          name: p.name,
          has: added.has(p.id) || (Array.isArray(p.track_ids) && p.track_ids.includes(trackId)),
        })),
      );
      setOpen(true);
    } catch (err) {
      console.warn("[add-to-playlist] load failed", err);
      setError(t("trackTable.loadPlaylistsFailed"));
    } finally {
      createdDuringLoad.current = null;
      addedDuringLoad.current = null;
      setLoading(false);
    }
  };

  // Close the playlist dropdown on outside click (the error bubble is dismissed
  // independently by useInlineError).
  useEffect(() => {
    if (!open) return;
    const handler = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) close();
    };
    document.addEventListener("mousedown", handler);
    return () => document.removeEventListener("mousedown", handler);
  }, [open, ref]);

  const version = popupVersion.current;
  const add = async (plId: string) => {
    setError(null);
    try {
      await api.user.addTracksToPlaylist(plId, [trackId]);
    } catch (err) {
      console.warn("[add-to-playlist] failed", err);
      if (popupVersion.current === version) {
        setError(t("trackTable.addToPlaylistFailed"));
        close();
      }
      return;
    }
    addedDuringLoad.current?.add(plId);
    setPlaylists((prev) => prev.map((p) => (p.id === plId ? { ...p, has: true } : p)));
    onDone?.();
  };

  return (
    <div ref={ref} className="relative inline-flex">
      <button
        onClick={toggle}
        disabled={loading}
        className="p-1 text-zinc-500 hover:text-green-500 cursor-pointer disabled:cursor-default"
        title={t("trackTable.addToPlaylist")}
      >
        {loading ? (
          <Loader2 className="w-4 h-4 animate-spin text-green-500" />
        ) : (
          <ListPlus className="w-4 h-4" />
        )}
      </button>
      {error && <InlineError message={error} />}
      {open && (
        <div
          className={`absolute z-[60] flex flex-col overflow-x-hidden overflow-y-auto overscroll-contain rounded-xl border border-zinc-700 bg-zinc-800 shadow-xl ${panel.positionClass}`}
          style={panel.style}
          onClick={(e) => e.stopPropagation()}
          onContextMenu={(e) => e.stopPropagation()}
        >
          <p className="shrink-0 px-3 py-1.5 text-xs text-zinc-500">
            {t("trackTable.addToPlaylist")}
          </p>
          <PlaylistPicker
            scrollPanel={panel.scrollPanel}
            items={playlists}
            trackIds={[trackId]}
            onAdd={add}
            onCreated={(playlist) => {
              createdDuringLoad.current?.set(playlist.id, playlist);
              const isCurrentPopup = popupVersion.current === version;
              const item = {
                id: playlist.id,
                name: playlist.name,
                has: playlist.track_ids?.includes(trackId) ?? false,
              };
              setPlaylists((prev) => {
                const existing = prev.find((p) => p.id === item.id);
                if (!existing) return [item, ...prev];
                if (!isCurrentPopup) return prev;
                return prev.map((p) => (p.id === item.id ? item : p));
              });
              onDone?.();
            }}
          />
        </div>
      )}
    </div>
  );
}

interface FavProps {
  trackId: string;
  initiallyFav?: boolean;
  disabled?: boolean;
  writeFavorite: (ids: string[], favorite: boolean) => Promise<boolean>;
}

export function FavBtn({ trackId, initiallyFav, disabled = false, writeFavorite }: FavProps) {
  const { t } = useTranslation();
  const fav = initiallyFav ?? false;
  const { error, setError, anchorRef: ref } = useInlineError();

  const toggle = async (e: React.MouseEvent) => {
    e.stopPropagation();
    const newFav = !fav;
    setError(null);
    try {
      await writeFavorite([trackId], newFav);
    } catch (err) {
      console.warn("[favorite] update failed", err);
      setError(t("trackTable.favoriteFailed"));
      return;
    }
  };

  return (
    <div ref={ref} className="relative inline-flex">
      <button
        onClick={toggle}
        disabled={disabled}
        className="p-1 cursor-pointer text-zinc-500 enabled:hover:text-red-400 disabled:cursor-not-allowed"
        title={fav ? t("player.removeFromFavorites") : t("player.addToFavorites")}
      >
        <Heart className={`w-4 h-4 ${fav ? "fill-current" : ""}`} />
      </button>
      {error && <InlineError message={error} />}
    </div>
  );
}

interface AddQueueProps {
  track: {
    id: string;
    title: string;
    duration: number;
    suffix?: string;
    file_format?: string;
    cover_image_id?: string;
    artists?: { artist_id: string; name: string; role: string }[];
    albums?: { id?: string; title?: string; cover_image_id?: string }[];
  };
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

export function AddQueueBtn({ track, versions }: AddQueueProps) {
  const { t } = useTranslation();
  const ps = usePlayer();
  const [open, setOpen] = useState(false);
  const [flipUp, setFlipUp] = useState(false);
  const { error, setError, anchorRef: ref } = useInlineError();
  const trackSuffix = track.suffix || track.file_format || "mp3";

  const hasVersions = versions && versions.length > 0;

  // Close the version dropdown on outside click (the error bubble is dismissed
  // independently by useInlineError).
  useEffect(() => {
    if (!open) {
      setFlipUp(false);
      return;
    }
    const handler = (e: MouseEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", handler);
    return () => document.removeEventListener("mousedown", handler);
  }, [open, ref]);

  const addTrack = async (
    id: string,
    title: string,
    dur: number,
    suffix: string,
    label?: string,
  ) => {
    setError(null);
    // A false result means the server sync failed after the local queue was
    // already updated; this is intentionally surfaced as a failure.
    const ok = await ps.addToQueue([
      {
        id,
        title,
        duration: dur,
        suffix: suffix || trackSuffix,
        cover_image_id: track.cover_image_id,
        artists: (track as any).artists,
        albums: (track as any).albums,
        version: (track as any).version,
        version_label: label || (track as any).version_label,
        versions: versions,
      },
    ]);
    if (!ok) {
      setError(t("trackTable.queueFailed"));
      return;
    }
    setOpen(false);
  };

  const handleClick = (e: React.MouseEvent) => {
    e.stopPropagation();
    if (hasVersions) {
      if (!open && ref.current) {
        const btnRect = ref.current.getBoundingClientRect();
        const estH = 80 + (versions?.length || 0) * 36;
        setFlipUp(btnRect.bottom + estH + 8 > window.innerHeight);
      }
      setOpen(!open);
    } else {
      addTrack(track.id, track.title, track.duration, trackSuffix);
    }
  };

  const posClass = flipUp ? "bottom-7" : "top-7";

  return (
    <div ref={ref} className="relative inline-flex">
      <button
        onClick={handleClick}
        className={`p-1 cursor-pointer transition-colors ${open ? "text-blue-400" : "text-zinc-500 hover:text-blue-400"}`}
        title={hasVersions ? t("player.selectVersionToAdd") : t("player.addToQueue")}
      >
        <Plus className="w-4 h-4" />
      </button>
      {error && <InlineError message={error} />}
      {open && hasVersions && (
        <div
          className={`absolute left-1/2 -translate-x-1/2 ${posClass} w-64 bg-zinc-800 border border-zinc-700 rounded-xl shadow-xl z-[60] py-1 max-h-72 overflow-y-auto`}
          onClick={(e) => e.stopPropagation()}
        >
          <p className="text-xs text-zinc-500 px-3 py-1.5">{t("player.selectVersion")}</p>
          <div className="border-t border-zinc-700 pt-1">
            <button
              onClick={() => addTrack(track.id, track.title, track.duration, trackSuffix)}
              className="w-full text-left px-3 py-1.5 text-sm hover:bg-zinc-700 cursor-pointer flex items-center gap-2"
            >
              <FileMusic className="w-3.5 h-3.5 text-green-500 flex-shrink-0" />
              <span className="text-zinc-200">
                {trackSuffix.toUpperCase()} · {track.title.slice(0, 15)}
              </span>
              <span className="text-xs text-green-500 ml-auto">{t("player.current")}</span>
            </button>
            {versions.map((v) => (
              <button
                key={v.id}
                onClick={() => addTrack(v.id, track.title, v.duration, v.suffix, v.version_label)}
                className="w-full text-left px-3 py-1.5 text-sm hover:bg-zinc-700 cursor-pointer flex items-center gap-2"
              >
                <FileMusic className="w-3.5 h-3.5 text-blue-400 flex-shrink-0" />
                <span className="text-zinc-300 truncate">{v.version_label}</span>
              </button>
            ))}
          </div>
        </div>
      )}
    </div>
  );
}
