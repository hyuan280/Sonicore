import { useState, useCallback, useEffect, useLayoutEffect, useMemo, useRef } from "react";
import { useTranslation } from "react-i18next";
import {
  Play,
  Clock,
  CheckSquare,
  Plus,
  ListPlus,
  Heart,
  Music,
  ChevronLeft,
  ChevronRight,
  ChevronDown,
} from "lucide-react";
import { Link } from "react-router-dom";
import { ROUTES } from "../lib/constants";
import { usePlayer } from "../stores/player";
import type { Playlist } from "../stores/playlists";
import { api } from "../api/client";
import { AddBtn, FavBtn, AddQueueBtn } from "./AddToPlaylist";
import { PlaylistPicker } from "./PlaylistPicker";
import { usePlaylistPanel } from "../hooks/usePlaylistPanel";
import ArtistLink from "./ArtistLink";
import HeatBadge from "./HeatBadge";
import TrackContextMenu from "./TrackContextMenu";
import { InlineError } from "./ui/inline-error";
import { DropdownMenu, MenuRadio } from "./ui/menu";
import { useInlineError } from "../hooks/useInlineError";
import { useTrackFavorites } from "../hooks/useTrackFavorites";
import type { SelectedTrack } from "../hooks/useTrackSelection";
import { usePerPageDropdown } from "../hooks/usePerPageDropdown";
import { trackSortOptions, type TrackSort } from "../hooks/useTrackSort";
import { formatDuration, coverImageUrl } from "../lib/utils";

export interface TrackRow {
  id: string;
  trackId?: string;
  title: string;
  duration: number;
  suffix?: string;
  cover_image_id?: string;
  heat?: number;
  artists?: { artist_id: string; name: string; role: string }[];
  albums?: { id: string; title?: string }[];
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

type BulkAction = "queue" | "playlist" | "favorite" | "extra";

// reportActionError lets page-provided actions surface failures through the
// table's inline error bubbles: pass a message to show it, or null to clear.
export type ReportActionError = (message: string | null) => void;

interface TrackTableProps {
  tracks: TrackRow[];
  header?: React.ReactNode;
  showArtist?: boolean;
  showAlbum?: boolean;
  showDuration?: boolean;
  onPlay: (pageIndex: number, listIndex: number) => void;
  currentTrackId?: string | null;
  multi: boolean;
  selected: ReadonlyMap<string, SelectedTrack>;
  onMultiToggle: () => void;
  onSelectRows: (rows: SelectedTrack[], checked: boolean) => void;
  bulkQueue?: boolean;
  bulkPlaylist?: boolean;
  bulkFavorite?: boolean;
  bulkBar?: boolean;
  extraBulkActions?: React.ReactNode | ((reportError: ReportActionError) => React.ReactNode);
  playlistFilter?: (pl: Playlist) => boolean;
  currentPlaylistName?: string;
  page?: number;
  perPage?: number;
  total?: number;
  onPageChange?: (page: number) => void;
  sort?: TrackSort;
  onSortChange?: (sort: TrackSort) => void;
  onPerPageChange?: (perPage: number) => void;
  extraColumn?: (track: TrackRow) => React.ReactNode;
  extraColumnHeader?: string;
  extraAction?: (track: TrackRow, index: number, reportError: ReportActionError) => React.ReactNode;
  emptyText?: React.ReactNode;
  onBulkChange?: () => void;
}

export default function TrackTable({
  tracks,
  header,
  showArtist = true,
  showAlbum = true,
  showDuration = true,
  onPlay,
  currentTrackId,
  multi,
  selected,
  onMultiToggle,
  onSelectRows,
  bulkQueue = true,
  bulkPlaylist = true,
  bulkFavorite = true,
  bulkBar = true,
  extraBulkActions,
  playlistFilter,
  currentPlaylistName,
  page: extPage,
  perPage: extPerPage = 30,
  total: extTotal,
  onPageChange,
  sort = "",
  onSortChange,
  onPerPageChange,
  extraColumn,
  extraColumnHeader,
  extraAction,
  emptyText,
  onBulkChange,
}: TrackTableProps) {
  const { t } = useTranslation();
  const player = usePlayer();
  const [playlistSession, setPlaylistSession] = useState<symbol | null>(null);
  const playlistRequest = useRef<symbol | null>(null);
  const bulkPlaylistAnchor = useRef<HTMLDivElement>(null);
  const bulkPlaylistPanel = usePlaylistPanel(bulkPlaylistAnchor, !!playlistSession);
  const createdDuringPlaylistLoad = useRef<Map<string, Playlist> | null>(null);
  const [playlists, setPlaylists] = useState<Playlist[]>([]);
  const [internalPage, setInternalPage] = useState(1);
  const [internalPerPage, setInternalPerPage] = useState(extPerPage);
  const [pageEditing, setPageEditing] = useState(false);
  const { perPageOpen, setPerPageOpen, perPageRef } = usePerPageDropdown();
  const [editValue, setEditValue] = useState("");
  const menuSequence = useRef(0);
  const [menu, setMenu] = useState<{
    session: number;
    track: TrackRow;
    x: number;
    y: number;
  } | null>(null);
  // The failing action is tracked so the bubble can be anchored to the button
  // that produced it, like the per-row buttons. Anchors reuse the shared
  // outside-click dismissal from useInlineError.
  const {
    error: bulkError,
    setError: setBulkError,
    anchorRef: bulkActionsRef,
  } = useInlineError<{ action: BulkAction; message: string }>();
  const {
    error: rowError,
    setError: setRowError,
    anchorRef: rowErrorRef,
  } = useInlineError<{ id: string; message: string }, HTMLSpanElement>();

  // In-flight operations may finish, but their UI results belong to this selection only.
  const selectionScope = useMemo(() => Symbol(), [multi, selected]);
  const bulkScope = useRef<symbol | null>(null);
  useLayoutEffect(() => {
    bulkScope.current = selectionScope;
    setBulkError(null);
    setPlaylistSession(null);
    return () => {
      bulkScope.current = null;
      playlistRequest.current = null;
      createdDuringPlaylistLoad.current = null;
    };
  }, [selectionScope, setBulkError]);

  const serverPaged = onPageChange != null;
  const perPage = serverPaged ? (extPerPage ?? 30) : internalPerPage;
  const total = extTotal != null && extTotal > 0 ? extTotal : tracks.length;
  const totalPages = Math.ceil(total / perPage);
  const lastPage = Math.max(1, totalPages);
  if (!serverPaged && internalPage > lastPage) setInternalPage(lastPage);
  const page = serverPaged ? (extPage ?? 1) : Math.min(internalPage, lastPage);

  const displayedTracks = serverPaged
    ? tracks
    : totalPages > 1
      ? tracks.slice((page - 1) * perPage, page * perPage)
      : tracks;

  const displayOffset = serverPaged
    ? (page - 1) * perPage
    : totalPages > 1
      ? (page - 1) * perPage
      : 0;

  // Use current table order where available. For unloaded server pages, use
  // the absolute row position captured at selection time (ties keep selection order).
  const orderedSelection = new Map(selected);
  tracks.forEach((row, i) => {
    if (selected.has(row.id)) {
      orderedSelection.set(row.id, { row, index: serverPaged ? displayOffset + i : i });
    }
  });
  const selectedByTrackId = new Map<string, TrackRow>();
  for (const { row } of [...orderedSelection.values()].sort((a, b) => a.index - b.index)) {
    // History can have multiple selected rows for the same song.
    const id = row.trackId || row.id;
    if (!selectedByTrackId.has(id)) selectedByTrackId.set(id, row);
  }
  const selectedTrackIds = [...selectedByTrackId.keys()];
  const allPageSelected =
    displayedTracks.length > 0 && displayedTracks.every((track) => selected.has(track.id));

  const favorites = useTrackFavorites([
    ...displayedTracks.map((track) => track.trackId || track.id),
    ...(multi && bulkBar && bulkFavorite ? selectedTrackIds : []),
  ]);
  const { favoriteIds, disabled: favoritesDisabled, write: writeFavorites } = favorites;
  const allSelectedFavorited =
    selectedTrackIds.length > 0 && selectedTrackIds.every((id) => favoriteIds.has(id));
  const menuTrack =
    menu &&
    displayedTracks.find(
      (track) => track.id === menu.track.id && track.trackId === menu.track.trackId,
    );
  useEffect(() => {
    if (menu && !menuTrack) setMenu(null);
  }, [menu, menuTrack]);

  const handlePageChange = (p: number) => {
    if (serverPaged) {
      onPageChange?.(p);
    } else {
      setInternalPage(p);
    }
  };
  const handlePerPageChange = (val: number) => {
    if (!serverPaged) {
      setInternalPerPage(val);
      setInternalPage(1);
    }
    onPerPageChange?.(val);
  };

  // A false result means the server sync failed after the local queue was
  // already updated; this is intentionally surfaced as a failure.
  const handleBulkQueue = useCallback(async () => {
    if (selectedByTrackId.size === 0) return;
    const scope = bulkScope.current;
    setBulkError(null);
    const ok = await player.addToQueue(
      Array.from(selectedByTrackId, ([id, t]) => ({
        id,
        title: t.title,
        duration: t.duration,
        suffix: t.suffix || "mp3",
        cover_image_id: t.cover_image_id,
        artists: t.artists,
        albums: t.albums,
        versions: t.versions,
      })),
    );
    if (!ok && scope === bulkScope.current) {
      setBulkError({ action: "queue", message: t("trackTable.queueFailed") });
    }
  }, [player, selectedByTrackId, setBulkError, t]);

  const handleBulkPlaylist = useCallback(
    async (plId: string) => {
      if (selectedTrackIds.length === 0) return;
      const scope = bulkScope.current;
      setBulkError(null);
      try {
        await api.user.addTracksToPlaylist(plId, selectedTrackIds);
      } catch (err) {
        console.warn("[track-table] bulk add to playlist failed", err);
        if (scope === bulkScope.current && playlistRequest.current === playlistSession) {
          setBulkError({ action: "playlist", message: t("trackTable.addToPlaylistFailed") });
          playlistRequest.current = null;
          setPlaylistSession(null);
        }
        return;
      }
      if (scope === bulkScope.current && playlistRequest.current === playlistSession) {
        playlistRequest.current = null;
        setPlaylistSession(null);
      }
      onBulkChange?.();
    },
    [selectedTrackIds, onBulkChange, playlistSession, setBulkError, t],
  );

  const handleBulkFavorite = useCallback(async () => {
    if (selectedTrackIds.length === 0 || favoritesDisabled) return;
    const scope = bulkScope.current;
    setBulkError(null);
    try {
      if (!(await writeFavorites(selectedTrackIds, !allSelectedFavorited))) return;
    } catch (err) {
      console.warn("[track-table] bulk favorite failed", err);
      if (scope === bulkScope.current) {
        setBulkError({ action: "favorite", message: t("trackTable.favoriteFailed") });
      }
      return;
    }
    onBulkChange?.();
  }, [
    selectedTrackIds,
    allSelectedFavorited,
    favoritesDisabled,
    writeFavorites,
    onBulkChange,
    setBulkError,
    t,
  ]);

  const openPlaylistDropdown = useCallback(async () => {
    const scope = bulkScope.current;
    setBulkError(null);
    if (playlistRequest.current) {
      playlistRequest.current = null;
      createdDuringPlaylistLoad.current = null;
      setPlaylistSession(null);
      return;
    }
    const session = Symbol();
    playlistRequest.current = session;
    const created = new Map<string, Playlist>();
    createdDuringPlaylistLoad.current = created;
    let d;
    try {
      d = await api.user.playlists();
    } catch (err) {
      console.warn("[track-table] load playlists failed", err);
      if (scope === bulkScope.current && playlistRequest.current === session) {
        playlistRequest.current = null;
        createdDuringPlaylistLoad.current = null;
        setBulkError({ action: "playlist", message: t("trackTable.loadPlaylistsFailed") });
      }
      return;
    }
    if (scope !== bulkScope.current || playlistRequest.current !== session) return;
    createdDuringPlaylistLoad.current = null;
    const merged = new Map<string, Playlist>((d.items || []).map((p: Playlist) => [p.id, p]));
    for (const [id, playlist] of created) {
      if (!merged.has(id)) merged.set(id, playlist);
    }
    let items = [...merged.values()];
    if (playlistFilter) items = items.filter(playlistFilter);
    setPlaylists(items);
    setPlaylistSession(session);
  }, [playlistFilter, setBulkError, t]);

  const commitPage = useCallback(
    (val: string) => {
      const v = parseInt(val);
      if (v >= 1 && v <= totalPages) handlePageChange(v);
      setPageEditing(false);
    },
    [totalPages, handlePageChange],
  );

  const startEdit = () => {
    setEditValue("");
    setPageEditing(true);
  };

  const menuSession = menu?.session;
  const closeMenu = useCallback(() => {
    setMenu((current) => (current?.session === menuSession ? null : current));
  }, [menuSession]);

  const currentSortLabel = t(
    trackSortOptions.find(({ value }) => value === sort)?.label ?? "songs.sortDefault",
  );
  const sortControl = onSortChange && (
    <>
      <DropdownMenu
        align="left"
        manageFocus
        trigger={(toggle, _open, ariaProps) => (
          <button
            type="button"
            {...ariaProps}
            aria-label={`${t("trackTable.sort")}: ${currentSortLabel}`}
            onClick={toggle}
            className="px-3 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 cursor-pointer transition-colors whitespace-nowrap"
          >
            {currentSortLabel} <ChevronDown className="w-4 h-4 inline-block -m-0.5" />
          </button>
        )}
      >
        {trackSortOptions.map(({ value, label }) => (
          <MenuRadio
            key={value}
            label={t(label)}
            checked={sort === value}
            onSelect={() => {
              if (value === sort) return;
              setMenu(null);
              if (!serverPaged) setInternalPage(1);
              onSortChange(value);
            }}
          />
        ))}
      </DropdownMenu>
      <span className="w-px h-4 bg-zinc-700" />
    </>
  );

  return (
    <div>
      <div className="sticky top-0 z-10 bg-black pb-2 space-y-2 px-6 pt-6">
        {header && <div>{header}</div>}
        {favorites.failed && (
          <p role="status" className="text-sm text-red-400">
            {t("trackTable.loadFavoritesFailed")}{" "}
            <button type="button" className="cursor-pointer underline" onClick={favorites.retry}>
              {t("common.retry")}
            </button>
          </p>
        )}
        {bulkBar ? (
          <div className="flex items-center justify-between gap-3">
            <div className="flex items-center gap-3">
              <button
                onClick={onMultiToggle}
                className={`flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-sm cursor-pointer transition-colors ${multi ? "bg-green-600/20 text-green-500" : "bg-zinc-800 text-zinc-400 hover:text-white"}`}
              >
                <CheckSquare className="w-4 h-4" />
                {multi && selected.size > 0
                  ? t("trackTable.selected", { count: selected.size })
                  : t("trackTable.select")}
              </button>
              {multi && selected.size > 0 && (
                <div ref={bulkActionsRef} className="relative flex items-center gap-2">
                  {bulkQueue && (
                    <div className="relative">
                      <button
                        onClick={handleBulkQueue}
                        className="flex items-center gap-1 px-3 py-1.5 rounded-lg text-sm bg-zinc-800 text-zinc-300 hover:bg-zinc-700 cursor-pointer"
                      >
                        <Plus className="w-4 h-4" /> {t("trackTable.queue")}
                      </button>
                      {bulkError?.action === "queue" && <InlineError message={bulkError.message} />}
                    </div>
                  )}
                  {bulkPlaylist && (
                    <div ref={bulkPlaylistAnchor} className="relative">
                      <button
                        onClick={openPlaylistDropdown}
                        className="flex items-center gap-1 px-3 py-1.5 rounded-lg text-sm bg-zinc-800 text-zinc-300 hover:bg-zinc-700 cursor-pointer"
                      >
                        <ListPlus className="w-4 h-4" /> {t("trackTable.playlist")}
                      </button>
                      {playlistSession && (
                        <div
                          className={`absolute z-50 flex flex-col overflow-x-hidden overflow-y-auto overscroll-contain rounded-xl border border-zinc-700 bg-zinc-800 shadow-xl ${bulkPlaylistPanel.positionClass}`}
                          style={bulkPlaylistPanel.style}
                          onClick={(e) => e.stopPropagation()}
                        >
                          <p className="shrink-0 px-3 py-1.5 text-xs text-zinc-500">
                            {t("trackTable.addToPlaylist")}
                          </p>
                          <PlaylistPicker
                            currentPlaylistName={currentPlaylistName}
                            scrollPanel={bulkPlaylistPanel.scrollPanel}
                            allowAlreadyAdded
                            items={playlists.map((p) => ({
                              id: p.id,
                              name: p.name,
                              has: selectedTrackIds.every((id) => p.track_ids?.includes(id)),
                            }))}
                            trackIds={selectedTrackIds}
                            onAdd={handleBulkPlaylist}
                            onCreated={(playlist) => {
                              createdDuringPlaylistLoad.current?.set(playlist.id, playlist);
                              if (!playlistFilter || playlistFilter(playlist)) {
                                setPlaylists((items) =>
                                  items.some((p) => p.id === playlist.id)
                                    ? items
                                    : [...items, playlist],
                                );
                              }
                              if (
                                bulkScope.current === selectionScope &&
                                playlistRequest.current === playlistSession
                              ) {
                                playlistRequest.current = null;
                                setPlaylistSession(null);
                              }
                              onBulkChange?.();
                            }}
                          />
                        </div>
                      )}
                      {bulkError?.action === "playlist" && (
                        <InlineError message={bulkError.message} />
                      )}
                    </div>
                  )}
                  {bulkFavorite && (
                    <div className="relative">
                      <button
                        onClick={handleBulkFavorite}
                        disabled={favoritesDisabled || selectedTrackIds.length === 0}
                        className="flex items-center gap-1 px-3 py-1.5 rounded-lg text-sm bg-zinc-800 text-zinc-300 enabled:hover:bg-zinc-700 cursor-pointer disabled:cursor-not-allowed"
                      >
                        <Heart
                          className={`w-4 h-4 ${allSelectedFavorited ? "fill-current" : ""}`}
                        />
                        {allSelectedFavorited
                          ? t("trackTable.unfavorite")
                          : t("trackTable.favorite")}
                      </button>
                      {bulkError?.action === "favorite" && (
                        <InlineError message={bulkError.message} />
                      )}
                    </div>
                  )}
                  {typeof extraBulkActions === "function" ? (
                    <div className="relative">
                      {extraBulkActions((message) => {
                        if (selectionScope === bulkScope.current) {
                          setBulkError(message ? { action: "extra", message } : null);
                        }
                      })}
                      {bulkError?.action === "extra" && <InlineError message={bulkError.message} />}
                    </div>
                  ) : (
                    extraBulkActions
                  )}
                </div>
              )}
            </div>
            {
              <div className="flex items-center gap-2 shrink-0">
                <span className="text-sm text-zinc-400">
                  {t("trackTable.tracks", { count: total })}
                </span>
                <div className="flex items-center bg-zinc-800 rounded-lg">
                  <div className="relative" ref={perPageRef}>
                    <button
                      onClick={() => setPerPageOpen(!perPageOpen)}
                      className="px-3 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 rounded-l-lg cursor-pointer transition-colors"
                    >
                      {perPage} <ChevronDown className="w-4 h-4 inline-block -m-0.5" />
                    </button>
                    {perPageOpen && (
                      <div
                        className="absolute top-full left-0 mt-1 bg-zinc-800 rounded-lg shadow-xl z-50 py-1"
                        onClick={() => setPerPageOpen(false)}
                      >
                        {[10, 20, 50].map((n) => (
                          <button
                            key={n}
                            onClick={() => handlePerPageChange(n)}
                            className={`w-full text-left px-3 py-1.5 text-sm cursor-pointer ${perPage === n ? "text-white" : "text-zinc-400 hover:text-white"}`}
                          >
                            {n}
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                  <span className="w-px h-4 bg-zinc-700" />
                  <div className="w-24 flex items-center justify-center relative shrink-0">
                    {pageEditing ? (
                      <>
                        <input
                          type="text"
                          inputMode="numeric"
                          value={editValue}
                          onChange={(e) => setEditValue(e.target.value)}
                          onBlur={() => commitPage(editValue)}
                          onKeyDown={(e) => {
                            if (e.key === "Enter") commitPage(editValue);
                          }}
                          autoFocus
                          placeholder={`/ ${totalPages || 1}`}
                          className="w-full text-center py-2 text-sm bg-transparent text-zinc-400 border-none outline-none"
                        />
                        {totalPages > 1 && (
                          <div className="absolute left-0 top-full mt-1 bg-zinc-800 rounded-lg shadow-xl z-50 py-1 max-h-48 overflow-y-auto min-w-[3rem]">
                            {Array.from({ length: totalPages }, (_, i) => i + 1).map((n) => (
                              <button
                                key={n}
                                onMouseDown={() => {
                                  handlePageChange(n);
                                  setPageEditing(false);
                                }}
                                className={`w-full text-center px-3 py-1.5 text-sm cursor-pointer ${n === page ? "text-white" : "text-zinc-400 hover:text-white"}`}
                              >
                                {n}
                              </button>
                            ))}
                          </div>
                        )}
                      </>
                    ) : totalPages > 1 ? (
                      <span
                        onClick={startEdit}
                        className="text-sm text-zinc-400 cursor-pointer hover:text-white hover:bg-zinc-700 w-full text-center py-2 transition-colors"
                      >
                        {page} / {totalPages}
                      </span>
                    ) : (
                      <span className="text-sm text-zinc-400 w-full text-center py-2">1 / 1</span>
                    )}
                  </div>
                  <span className="w-px h-4 bg-zinc-700" />
                  {sortControl}
                  <button
                    disabled={page <= 1}
                    onClick={() => handlePageChange(page - 1)}
                    className="flex items-center justify-center gap-1 px-2 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 disabled:opacity-30 disabled:hover:bg-transparent cursor-pointer transition-colors min-w-[3.5rem]"
                  >
                    <ChevronLeft className="w-4 h-4" />
                    {t("trackTable.prev")}
                  </button>
                  <span className="w-px h-4 bg-zinc-700" />
                  <button
                    disabled={page >= totalPages}
                    onClick={() => handlePageChange(page + 1)}
                    className="flex items-center gap-1 px-2 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 rounded-r-lg disabled:opacity-30 min-w-[3.5rem] justify-center disabled:hover:bg-transparent cursor-pointer transition-colors"
                  >
                    {t("trackTable.next")}
                    <ChevronRight className="w-4 h-4" />
                  </button>
                </div>
              </div>
            }
          </div>
        ) : (
          <div className="flex items-center justify-end gap-2">
            <span className="text-sm text-zinc-400">{total} tracks</span>
            <div className="flex items-center bg-zinc-800 rounded-lg">
              <div className="relative" ref={perPageRef}>
                <button
                  onClick={() => setPerPageOpen(!perPageOpen)}
                  className="px-3 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 rounded-l-lg cursor-pointer transition-colors"
                >
                  {perPage}
                </button>
                {perPageOpen && (
                  <div
                    className="absolute top-full left-0 mt-1 bg-zinc-800 rounded-lg shadow-xl z-50 py-1"
                    onClick={() => setPerPageOpen(false)}
                  >
                    {[10, 20, 50].map((n) => (
                      <button
                        key={n}
                        onClick={() => handlePerPageChange(n)}
                        className={`w-full text-left px-3 py-1.5 text-sm cursor-pointer ${perPage === n ? "text-white" : "text-zinc-400 hover:text-white"}`}
                      >
                        {n}
                      </button>
                    ))}
                  </div>
                )}
              </div>
              <span className="w-px h-4 bg-zinc-700" />
              <div className="w-24 flex items-center justify-center relative shrink-0">
                {pageEditing ? (
                  <>
                    <input
                      type="text"
                      inputMode="numeric"
                      value={editValue}
                      onChange={(e) => setEditValue(e.target.value)}
                      onBlur={() => commitPage(editValue)}
                      onKeyDown={(e) => {
                        if (e.key === "Enter") commitPage(editValue);
                      }}
                      autoFocus
                      placeholder={`/ ${totalPages || 1}`}
                      className="w-full text-center py-2 text-sm bg-transparent text-zinc-400 border-none outline-none"
                    />
                    {totalPages > 1 && (
                      <div className="absolute left-0 top-full mt-1 bg-zinc-800 rounded-lg shadow-xl z-50 py-1 max-h-48 overflow-y-auto min-w-[3rem]">
                        {Array.from({ length: totalPages }, (_, i) => i + 1).map((n) => (
                          <button
                            key={n}
                            onMouseDown={() => {
                              handlePageChange(n);
                              setPageEditing(false);
                            }}
                            className={`w-full text-center px-3 py-1.5 text-sm cursor-pointer ${n === page ? "text-white" : "text-zinc-400 hover:text-white"}`}
                          >
                            {n}
                          </button>
                        ))}
                      </div>
                    )}
                  </>
                ) : totalPages > 1 ? (
                  <span
                    onClick={startEdit}
                    className="text-sm text-zinc-400 cursor-pointer hover:text-white hover:bg-zinc-700 w-full text-center py-2 transition-colors"
                  >
                    {page} / {totalPages}
                  </span>
                ) : (
                  <span className="text-sm text-zinc-400 w-full text-center py-2">1 / 1</span>
                )}
              </div>
              <span className="w-px h-4 bg-zinc-700" />
              {sortControl}
              <button
                disabled={page <= 1}
                onClick={() => handlePageChange(page - 1)}
                className="flex items-center justify-center gap-1 px-2 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 disabled:opacity-30 disabled:hover:bg-transparent cursor-pointer transition-colors min-w-[3.5rem]"
              >
                <ChevronLeft className="w-4 h-4" />
                {t("trackTable.prev")}
              </button>
              <span className="w-px h-4 bg-zinc-700" />
              <button
                disabled={page >= totalPages}
                onClick={() => handlePageChange(page + 1)}
                className="flex items-center gap-1 px-2 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 rounded-r-lg disabled:opacity-30 min-w-[3.5rem] justify-center disabled:hover:bg-transparent cursor-pointer transition-colors"
              >
                {t("trackTable.next")}
                <ChevronRight className="w-4 h-4" />
              </button>
            </div>
          </div>
        )}
        <div className="flex items-center gap-1 text-xs text-zinc-500 px-4 py-2 border-b border-zinc-800">
          <div className="flex items-center gap-1 w-1/2 shrink-0">
            {multi ? (
              <label className="flex items-center justify-center cursor-pointer shrink-0 w-10">
                <input
                  type="checkbox"
                  aria-label={t("trackTable.selectCurrentPage")}
                  checked={allPageSelected}
                  disabled={displayedTracks.length === 0}
                  onChange={(e) =>
                    onSelectRows(
                      displayedTracks.map((row, i) => ({ row, index: displayOffset + i })),
                      e.target.checked,
                    )
                  }
                  className="accent-green-500 cursor-pointer"
                />
              </label>
            ) : (
              <span className="w-10 shrink-0" />
            )}
            <span className="w-7 text-right shrink-0">{t("trackTable.number")}</span>
            <span className="flex-1 min-w-0 ml-3">{t("trackTable.title")}</span>
          </div>
          <div className="flex items-center gap-1 flex-1">
            <span className="w-20 shrink-0" />
            <span className="flex-1 min-w-0" />
            {showArtist && (
              <span className="w-24 shrink-0 text-center hidden sm:block">
                {t("trackTable.artist")}
              </span>
            )}
            {showAlbum && (
              <span className="w-[120px] shrink-0 text-center hidden sm:block">
                {t("trackTable.album")}
              </span>
            )}
            {showDuration && (
              <span className="w-16 shrink-0 text-center">
                <Clock className="w-3 h-3 inline" />
              </span>
            )}
            {extraColumnHeader && (
              <span className="min-w-[80px] max-w-[140px] shrink-0 text-center hidden sm:block">
                {extraColumnHeader}
              </span>
            )}
            {extraAction && <span className="w-10" />}
          </div>
        </div>
      </div>

      <div className="space-y-1 px-6 pb-24">
        {displayedTracks.map((t, i) => {
          const tId = t.trackId || t.id;
          const isCurrent = currentTrackId === tId;
          const displayIdx = displayOffset + i;
          const album = t.albums?.[0];
          return (
            <div
              key={t.id}
              onContextMenu={(e) => {
                e.preventDefault();
                setMenu({ session: ++menuSequence.current, track: t, x: e.clientX, y: e.clientY });
              }}
              className={`flex items-center gap-1 px-4 py-0 rounded-lg group transition-colors ${isCurrent ? "bg-green-600/10" : "hover:bg-zinc-800/50"}`}
            >
              <div className="flex items-center gap-1 w-1/2 min-w-0 shrink-0">
                <div
                  className="w-10 h-10 rounded shrink-0 bg-zinc-800 flex items-center justify-center overflow-hidden relative group cursor-pointer"
                  onClick={(e) => {
                    e.stopPropagation();
                    if (multi) onSelectRows([{ row: t, index: displayIdx }], !selected.has(t.id));
                    else onPlay(i, displayIdx);
                  }}
                >
                  {t.cover_image_id ? (
                    <img
                      src={coverImageUrl(t.cover_image_id, 64)}
                      alt=""
                      className={`w-full h-full object-cover ${multi && selected.has(t.id) ? "opacity-60" : ""}`}
                      onError={(e) => {
                        (e.target as HTMLImageElement).style.display = "none";
                        (e.target as HTMLImageElement).nextElementSibling?.classList.remove(
                          "hidden",
                        );
                      }}
                    />
                  ) : null}
                  <Music
                    className={`w-3.5 h-3.5 text-zinc-600 ${t.cover_image_id ? "hidden" : ""}`}
                  />
                  {!multi && (
                    <div className="absolute inset-0 flex items-center justify-center bg-black/30 rounded opacity-0 group-hover:opacity-100 transition-opacity">
                      <Play className="w-5 h-5 text-white" />
                    </div>
                  )}
                  {multi && (
                    <div className="absolute inset-0 flex items-center justify-center bg-black/20 rounded">
                      {selected.has(t.id) ? (
                        <CheckSquare className="w-5 h-5 text-green-400" />
                      ) : (
                        <span className="w-5 h-5 rounded border-2 border-zinc-400" />
                      )}
                    </div>
                  )}
                </div>
                <div
                  className="w-7 shrink-0 justify-end inline-flex items-center"
                  onClick={(e) => {
                    e.stopPropagation();
                    onPlay(i, displayIdx);
                  }}
                >
                  <span className={`text-sm ${isCurrent ? "text-green-500" : "text-zinc-500"}`}>
                    {displayIdx + 1}
                  </span>
                </div>
                <span
                  className="flex-1 min-w-[200px] flex items-center gap-2 ml-3 text-sm cursor-pointer overflow-hidden"
                  onClick={() => onPlay(i, displayIdx)}
                >
                  <span className={`truncate min-w-0 ${isCurrent ? "text-green-500" : ""}`}>
                    {t.title}
                  </span>
                  <HeatBadge heat={t.heat} />
                </span>
              </div>
              <div className="flex items-center gap-1 flex-1 min-w-0">
                <span className="w-20 shrink-0 flex items-center justify-end gap-0.5">
                  <AddQueueBtn
                    track={{
                      id: tId,
                      title: t.title,
                      duration: t.duration,
                      suffix: t.suffix,
                      cover_image_id: t.cover_image_id,
                      artists: t.artists,
                      albums: t.albums,
                    }}
                    versions={t.versions}
                  />
                  <AddBtn trackId={tId} />
                  <FavBtn
                    trackId={tId}
                    initiallyFav={favoriteIds.has(tId)}
                    disabled={favoritesDisabled}
                    writeFavorite={writeFavorites}
                  />
                </span>
                <span className="flex-1 min-w-0" />
                {showArtist && (
                  <span className="w-24 shrink-0 text-sm text-zinc-400 truncate text-center hidden sm:block">
                    <ArtistLink artists={t.artists} />
                  </span>
                )}
                {showAlbum && (
                  <span
                    className="w-[120px] shrink-0 truncate text-center text-sm text-zinc-500 hidden sm:block"
                    title={album?.title}
                  >
                    {album?.id ? (
                      <Link
                        to={`${ROUTES.albums}/${album.id}`}
                        className="hover:text-white transition-colors"
                        onClick={(e) => e.stopPropagation()}
                      >
                        {album.title}
                      </Link>
                    ) : (
                      album?.title
                    )}
                  </span>
                )}
                {showDuration && (
                  <span className="w-16 shrink-0 text-center text-sm text-zinc-400">
                    {formatDuration(t.duration)}
                  </span>
                )}
                {extraColumn && (
                  <span className="min-w-[80px] max-w-[140px] shrink-0 text-center hidden sm:block">
                    {extraColumn(t)}
                  </span>
                )}
                {extraAction && (
                  <span
                    ref={rowError?.id === t.id ? rowErrorRef : undefined}
                    className="relative w-10 shrink-0 text-center"
                  >
                    {extraAction(t, i, (message) =>
                      setRowError(message ? { id: t.id, message } : null),
                    )}
                    {rowError?.id === t.id && <InlineError message={rowError.message} />}
                  </span>
                )}
              </div>
            </div>
          );
        })}
        {tracks.length === 0 && (
          <p className="text-zinc-500 text-center py-12">
            {emptyText || t("trackTable.noTracksFound")}
          </p>
        )}
      </div>

      {menu && menuTrack && (
        <TrackContextMenu
          key={menu.session}
          track={menuTrack}
          x={menu.x}
          y={menu.y}
          favoriteIds={favoriteIds}
          favoritesDisabled={favoritesDisabled}
          writeFavorite={writeFavorites}
          onPlaylistChange={onBulkChange}
          playlistFilter={playlistFilter}
          currentPlaylistName={currentPlaylistName}
          onClose={closeMenu}
        />
      )}
    </div>
  );
}
