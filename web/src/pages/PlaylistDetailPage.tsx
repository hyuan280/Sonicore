import { useEffect, useMemo, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useParams, useNavigate } from "react-router-dom";
import { ROUTES } from "../lib/constants";
import { api } from "../api/client";
import { usePlayer, type PlayerTrack } from "../stores/player";
import { usePlaylists } from "../stores/playlists";
import { Button } from "../components/ui/button";
import { Trash2, ListMusic, X } from "lucide-react";
import TrackTable, { type TrackRow, type ReportActionError } from "../components/TrackTable";
import { useTrackSort } from "../hooks/useTrackSort";
import { usePerPage } from "../hooks/usePerPage";
import { useTrackSelection } from "../hooks/useTrackSelection";
import type { PlaylistDetailResponse } from "../types";

export default function PlaylistDetailPage() {
  const { id } = useParams();
  return id ? <PlaylistDetail key={id} id={id} /> : null;
}

function PlaylistDetail({ id }: { id: string }) {
  const { t } = useTranslation();
  const navigate = useNavigate();
  const setQueue = usePlayer((state) => state.setQueue);
  const currentPlaylistId = usePlayer((state) => state.currentPlaylistId);
  const currentTrackId = usePlayer((state) => state.track?.id ?? null);
  const { remove: removePlaylist } = usePlaylists();
  const [playlist, setPlaylist] = useState<PlaylistDetailResponse | null>(null);
  const [perPage, setPerPage] = usePerPage("tracks", 20);
  const { multi, selected, onMultiToggle, onSelectRows, clearSelection, removeSelection } =
    useTrackSelection();
  const [delConfirm, setDelConfirm] = useState(false);
  const [searchQ, setSearchQ] = useState("");
  const [sort, setSort] = useTrackSort();
  const loadVersion = useRef(0);

  const load = () => {
    const version = ++loadVersion.current;
    api.user.getPlaylist(id, true).then((p) => {
      // An older refresh may still contain tracks removed by a newer action.
      if (version === loadVersion.current) setPlaylist(p);
    });
  };

  useEffect(() => {
    load();
  }, [id]);

  const handleDelete = async () => {
    const ok = await removePlaylist(id);
    if (!ok) return;
    navigate(ROUTES.playlists);
  };

  const applyRemoval = (ids: string[]) => {
    const removed = new Set(ids);
    setPlaylist((current) => {
      if (!current?.tracks) return current;
      return { ...current, tracks: current.tracks.filter((track) => !removed.has(track.id)) };
    });
    removeSelection(ids);
    load();
  };

  const removeTrack = async (trackId: string, report: ReportActionError) => {
    report(null);
    try {
      await api.user.removeTracksFromPlaylist(id, [trackId]);
    } catch (err) {
      console.warn("[playlist] remove track failed", err);
      report(t("trackTable.removeFailed"));
      return;
    }
    applyRemoval([trackId]);
  };

  const batchRemove = async (report: ReportActionError) => {
    const ids = [...selected.keys()];
    if (ids.length === 0 || !confirm(t("playlist.removeTracks", { count: ids.length }))) return;
    report(null);
    try {
      await api.user.removeTracksFromPlaylist(id, ids);
    } catch (err) {
      console.warn("[playlist] batch remove failed", err);
      report(t("trackTable.removeFailed"));
      return;
    }
    applyRemoval(ids);
  };

  const changeSearch = (value: string) => {
    if (value.trim().toLowerCase() !== searchQ.trim().toLowerCase()) clearSelection();
    setSearchQ(value);
  };

  const rawTracks = playlist?.tracks;
  const filteredRaw = useMemo(() => {
    const query = searchQ.trim().toLowerCase();
    const tracks = rawTracks ?? [];
    const matched = query
      ? tracks.filter((track) => track.title.toLowerCase().includes(query))
      : tracks;
    if (!sort) return matched;

    const ranked = matched.map((track) => {
      let value: number;
      if (sort === "recent") {
        const time = track.last_played_at == null ? NaN : Date.parse(track.last_played_at);
        value = Number.isFinite(time) ? time : -Infinity;
      } else {
        value = sort === "heat" ? track.heat : track.play_count;
      }
      return { track, value };
    });
    ranked.sort((a, b) => {
      if (a.value !== b.value) return a.value > b.value ? -1 : 1;
      return a.track.title.localeCompare(b.track.title);
    });
    return ranked.map(({ track }) => track);
  }, [rawTracks, searchQ, sort]);

  if (!playlist) return <div className="p-6 text-zinc-500">{t("common.loading")}</div>;
  const tracks: TrackRow[] = filteredRaw.map((t) => ({
    id: t.id,
    title: t.title,
    duration: t.duration,
    suffix: t.file_format || t.suffix || "mp3",
    cover_image_id: t.cover_image_id,
    heat: t.heat,
    artists: t.artists,
    albums: t.albums,
    versions: t.versions,
  }));

  return (
    <div>
      <TrackTable
        tracks={tracks}
        perPage={perPage}
        sort={sort}
        onSortChange={setSort}
        onPerPageChange={setPerPage}
        header={
          <div className="relative flex items-center">
            <div className="flex items-center gap-3 shrink-0">
              <ListMusic
                className={`w-8 h-8 ${id && currentPlaylistId === id ? "text-green-500" : "text-zinc-500"}`}
              />
              <div>
                <h1 className="text-xl font-bold">{playlist.name}</h1>
              </div>
              <span className="text-xs text-zinc-500 self-end pb-0.5">
                {filteredRaw.length} tracks
              </span>
            </div>
            <div className="absolute left-1/2 -translate-x-1/2 w-full max-w-[60%] min-w-[200px] px-4">
              <input
                type="text"
                placeholder={t("search.searchPlaylist")}
                value={searchQ}
                onChange={(e) => changeSearch(e.target.value)}
                className="w-full px-3 py-1.5 pr-8 text-sm bg-zinc-800 text-zinc-300 border-none outline-none placeholder-zinc-500"
              />
              {searchQ && (
                <button
                  onClick={() => changeSearch("")}
                  className="absolute right-5 top-1/2 -translate-y-1/2 p-1 text-zinc-500 hover:text-white cursor-pointer"
                >
                  <X className="w-4 h-4" />
                </button>
              )}
            </div>
            <div className="flex-1" />
            <div className="flex gap-1">
              {delConfirm ? (
                <div className="flex gap-1 items-center">
                  <button
                    onClick={() => {
                      handleDelete();
                      setDelConfirm(false);
                    }}
                    className="text-xs px-2 py-1 rounded bg-red-600/20 text-red-400 hover:bg-red-600/30 cursor-pointer"
                  >
                    {t("common.delete")}
                  </button>
                  <button
                    onClick={() => setDelConfirm(false)}
                    className="text-xs px-2 py-1 rounded text-zinc-500 hover:text-white cursor-pointer"
                  >
                    {t("common.no")}
                  </button>
                </div>
              ) : (
                <Button variant="ghost" size="sm" onClick={() => setDelConfirm(true)}>
                  <Trash2 className="w-4 h-4" />
                </Button>
              )}
            </div>
          </div>
        }
        multi={multi}
        selected={selected}
        onMultiToggle={onMultiToggle}
        onSelectRows={onSelectRows}
        playlistFilter={(pl) => pl.id !== id}
        currentPlaylistName={playlist?.name}
        extraBulkActions={(reportError) => (
          <button
            onClick={() => batchRemove(reportError)}
            className="flex items-center gap-1 px-3 py-1.5 rounded-lg text-sm bg-zinc-800 text-zinc-300 hover:bg-zinc-700 cursor-pointer"
          >
            <Trash2 className="w-4 h-4" /> {t("trackTable.remove")}
          </button>
        )}
        onPlay={(_pageIndex, listIndex) => {
          const playerTracks: PlayerTrack[] = filteredRaw.map((t) => ({
            id: t.id,
            title: t.title,
            duration: t.duration,
            suffix: t.file_format || t.suffix || "mp3",
            cover_image_id: t.cover_image_id,
            artists: t.artists,
            albums: t.albums,
            version: t.version,
            version_label: t.version_label,
          }));
          setQueue(playerTracks, listIndex, id);
        }}
        currentTrackId={currentTrackId}
        extraAction={(row, _i, reportError) => (
          <button
            aria-label={t("trackTable.remove")}
            onClick={(e) => {
              e.stopPropagation();
              removeTrack(row.id, reportError);
            }}
            className="text-zinc-500 hover:text-red-400 opacity-0 group-hover:opacity-100 cursor-pointer"
          >
            <Trash2 className="w-4 h-4" />
          </button>
        )}
        emptyText={t("trackTable.noTracksPlaylist")}
      />
    </div>
  );
}
