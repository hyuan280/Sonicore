import { useCallback, useEffect, useState, useRef, useMemo } from "react";
import { useTranslation } from "react-i18next";
import { useParams, useNavigate } from "react-router-dom";
import { ROUTES } from "../lib/constants";
import { useJukebox, type JukeboxStatus } from "../stores/jukebox";
import { usePlayer } from "../stores/player";
import { useLibrary } from "../stores/library";
import { api } from "../api/client";
import { Button } from "../components/ui/button";
import { Input } from "../components/ui/input";
import { translateApiError } from "../i18n/errorCodes";
import {
  Play,
  Pause,
  SkipBack,
  SkipForward,
  Shuffle,
  Trash2,
  Repeat,
  Repeat1,
  Turntable,
  Settings,
  ArrowUpFromLine,
  Loader2,
  Plus,
  Search,
  Check,
  X,
  ChevronLeft,
  ChevronRight,
} from "lucide-react";
import { Link } from "react-router-dom";
import { formatDuration, performerNames, parseLRC, findCurrentLine } from "../lib/utils";
import ArtistLink from "../components/ArtistLink";
import HeatBadge from "../components/HeatBadge";
import type { TrackArtist } from "../types";

// tracksByIds serializes domain.Track directly, so artists carry a nested
// artist.name and have no top-level name (unlike browse.go's buildTrackArtists);
// types/index.ts TrackArtist covers both shapes.
type QueueAlbum = { id: string; title?: string; track?: number; disc_number?: number };

type QueueTrackMeta = {
  title: string;
  artist: string;
  album: string;
  heat?: number;
  artists?: TrackArtist[];
  albums?: QueueAlbum[];
};

export default function JukeboxDetailPage() {
  const { id } = useParams<{ id: string }>();
  const navigate = useNavigate();
  const { t } = useTranslation();
  const { delete: delJbx, updatePlaying } = useJukebox();
  const ps = usePlayer();

  const [status, _setStatus] = useState<JukeboxStatus | null>(null);
  const setStatus = useCallback(
    (s: JukeboxStatus | null) => {
      _setStatus(s);
      if (id) updatePlaying(id, s?.state === "playing");
    },
    [id, updatePlaying],
  );
  const [jbxName, setJbxName] = useState("Jukebox");
  const [volume, setVolume] = useState(0.8);
  const [showSettings, setShowSettings] = useState(false);
  const [pushing, setPushing] = useState(false);
  const [queueTracks, setQueueTracks] = useState<Record<string, QueueTrackMeta>>({});
  const [tab, setTab] = useState<"queue" | "lyrics">("queue");
  const [showPicker, setShowPicker] = useState(false);
  const [playPos, setPlayPos] = useState(0);
  const [trackLyrics, setTrackLyrics] = useState<{
    trackId: string;
    text: string;
    format: string;
    offset: number;
  } | null>(null);
  const wsRef = useRef<WebSocket | null>(null);
  const queueIdsRef = useRef("");
  const baseRef = useRef<{ pos: number; at: number }>({ pos: 0, at: 0 });
  const lyricsScrollRef = useRef<HTMLDivElement>(null);

  const isPlaying = status?.state === "playing";
  const track = status?.track;
  const playMode = status?.play_mode || "normal";
  const queue = status?.queue || [];
  const queueIdx = status?.queue_idx ?? 0;
  const hasTracks = queue.length > 0;
  const duration = track?.duration ?? 0;
  const remaining = Math.ceil(Math.max(0, duration - playPos));
  const queuedIds = useMemo(() => new Set(queue), [status?.queue]);
  const activeLyrics = trackLyrics?.trackId === track?.id ? trackLyrics : null;
  const lyrics = activeLyrics?.text ?? "";
  const lyricsFormat = activeLyrics?.format;
  const lyricsOffset = activeLyrics?.offset ?? 0;

  const lrcLines = useMemo(
    () => (lyricsFormat === "lrc" ? parseLRC(lyrics) : []),
    [lyrics, lyricsFormat],
  );
  const currentLineIdx = useMemo(
    () => findCurrentLine(lrcLines, playPos + lyricsOffset),
    [lrcLines, playPos, lyricsOffset],
  );

  useEffect(() => {
    const key = queue.join(",");
    if (!key || key === queueIdsRef.current) return;
    queueIdsRef.current = key;
    api.data
      .tracksByIds(queue)
      .then((d) => {
        const map: Record<string, QueueTrackMeta> = {};
        for (const t of d.tracks || []) {
          map[t.id] = {
            title: t.title,
            artist: performerNames(t.artists) || "",
            album: t.albums?.[0]?.album?.title || "",
            heat: t.heat,
            artists: t.artists,
            albums:
              t.albums?.map((a: any) => ({
                id: a.id,
                title: a.album?.title,
                track: a.track,
                disc_number: a.disc_number,
              })) || [],
          };
        }
        setQueueTracks(map);
      })
      .catch(() => {});
  }, [queue.join(",")]);

  useEffect(() => {
    if (!id) return;
    const sessionToken = localStorage.getItem("session_token") || "";
    const wsUrl = `${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/ws/${encodeURIComponent(sessionToken)}?channel=jukebox:${id}`;
    console.log("[ws] connecting:", wsUrl);
    const ws = new WebSocket(wsUrl);
    wsRef.current = ws;
    ws.onopen = () => console.log("[ws] connected:", id);
    ws.onerror = (e) => console.error("[ws] error:", id, e);
    ws.onclose = (e) => console.log("[ws] closed:", id, e.code, e.reason);
    ws.onmessage = (e) => {
      try {
        const data = JSON.parse(e.data);
        if (data.event === "state_change" && data.status) {
          setStatus(data.status);
        }
      } catch {}
    };

    api.jukebox
      .status(id)
      .then(setStatus)
      .catch(() => {});

    return () => {
      ws.close();
    };
  }, [id]);

  useEffect(() => {
    if (status?.volume !== undefined) setVolume(status.volume);
  }, [status?.volume]);

  // Countdown anchor: the server reports the live position whenever playback
  // state changes (play/next/volume/...). Anchor to it and let the browser tick
  // the remaining time locally between updates.
  useEffect(() => {
    baseRef.current = { pos: status?.position ?? 0, at: Date.now() };
    setPlayPos(status?.position ?? 0);
  }, [status]);

  useEffect(() => {
    if (!isPlaying) return;
    const tick = () => {
      const { pos, at } = baseRef.current;
      const p = pos + (Date.now() - at) / 1000;
      setPlayPos(duration > 0 ? Math.min(p, duration) : p);
    };
    tick();
    const iv = setInterval(tick, 250);
    return () => clearInterval(iv);
  }, [isPlaying, track?.id, duration, status?.play_epoch]);

  useEffect(() => {
    const trackId = track?.id;
    if (!trackId) return;
    let cancelled = false;
    api.data
      .lyrics(trackId)
      .then((d) => {
        if (cancelled) return;
        setTrackLyrics({
          trackId,
          text: d.lyrics || "",
          format: d.format || "",
          offset: d.lyrics_offset ?? 0,
        });
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [track?.id]);

  useEffect(() => {
    if (tab !== "lyrics") return;
    const container = lyricsScrollRef.current;
    const el = container?.querySelector<HTMLElement>('[data-current="true"]');
    if (!container) return;
    const top = el
      ? container.scrollTop +
        el.getBoundingClientRect().top -
        container.getBoundingClientRect().top -
        (container.clientHeight - el.offsetHeight) / 2
      : 0;
    container.scrollTo({ top, behavior: "smooth" });
  }, [currentLineIdx, lrcLines, tab]);

  useEffect(() => {
    if (!id) return;
    api.jukebox
      .get(id)
      .then((j) => {
        setJbxName(j.name || "Jukebox");
      })
      .catch(() => {});
  }, [id]);

  const handlePlay = async () => {
    if (!id || !queue.length) return;
    const idx = queueIdx >= 0 && queueIdx < queue.length ? queueIdx : 0;
    const res = await api.jukebox.play(id, queue[idx]);
    if (res) setStatus(res);
  };
  const handleStop = async () => {
    if (!id) return;
    const res = await api.jukebox.stop(id);
    if (res) setStatus(res);
  };
  const handlePrev = async () => {
    if (!id) return;
    const res = await api.jukebox.prev(id);
    if (res) setStatus(res);
  };
  const handleNext = async () => {
    if (!id) return;
    const res = await api.jukebox.next(id);
    if (res) setStatus(res);
  };
  const handleMode = async () => {
    const modes = ["normal", "repeat_all", "repeat_one", "shuffle"];
    const next = modes[(modes.indexOf(playMode) + 1) % modes.length];
    if (!id) return;
    const res = await api.jukebox.mode(id, next);
    if (res) setStatus(res);
  };
  const handleVol = (v: number) => {
    setVolume(v);
  };
  const handleVolCommit = async (v: number) => {
    if (!id) return;
    const res = await api.jukebox.volume(id, v);
    if (res) setStatus(res);
  };
  const handleClear = async () => {
    if (!id) return;
    const res = await api.jukebox.clearQueue(id);
    if (res) setStatus(res);
  };
  const handleDelete = async () => {
    if (!id) return;
    await delJbx(id);
    navigate(ROUTES.jukebox);
  };

  const handlePushQueue = async () => {
    if (!id || ps.queue.length === 0) return;
    setPushing(true);
    try {
      await api.jukebox.setQueue(
        id,
        ps.queue.map((t) => t.id),
      );
      const s = await api.jukebox.status(id);
      if (s) setStatus(s);
    } finally {
      setPushing(false);
    }
  };

  const handleQueueChanged = useCallback(async () => {
    if (!id) return;
    const s = await api.jukebox.status(id);
    if (s) setStatus(s);
  }, [id, setStatus]);

  const modeLabel =
    playMode === "normal"
      ? "Normal"
      : playMode === "repeat_all"
        ? "Repeat all"
        : playMode === "repeat_one"
          ? "Repeat one"
          : "Shuffle";
  const ModeIcon = playMode === "shuffle" ? Shuffle : playMode === "repeat_one" ? Repeat1 : Repeat;

  const [delConfirm, setDelConfirm] = useState(false);
  const role = localStorage.getItem("role");
  const isAdmin = role === "admin" || role === "super_admin";

  return (
    <div className="pb-24">
      <div className="sticky top-0 z-10 bg-black pb-2 space-y-6 px-6 pt-6">
        {/* Header */}
        <div className="flex items-center justify-between">
          <div className="flex items-center gap-3">
            <Turntable className={`w-8 h-8 ${isPlaying ? "text-green-500" : "text-zinc-600"}`} />
            <h1 className="text-xl font-bold">{jbxName}</h1>
          </div>
          <div className="flex gap-1">
            {isAdmin && (
              <Button variant="ghost" size="sm" onClick={() => setShowSettings(!showSettings)}>
                <Settings className="w-4 h-4" />
              </Button>
            )}
            {isAdmin &&
              (delConfirm ? (
                <div className="flex gap-1 items-center">
                  <button
                    onClick={() => {
                      handleDelete();
                      setDelConfirm(false);
                    }}
                    className="text-xs px-2 py-1 rounded bg-red-600/20 text-red-400 hover:bg-red-600/30 cursor-pointer"
                  >
                    {t("jukebox.delete")}
                  </button>
                  <button
                    onClick={() => setDelConfirm(false)}
                    className="text-xs px-2 py-1 rounded text-zinc-500 hover:text-white cursor-pointer"
                  >
                    {t("jukebox.no")}
                  </button>
                </div>
              ) : (
                <Button variant="ghost" size="sm" onClick={() => setDelConfirm(true)}>
                  <Trash2 className="w-4 h-4" />
                </Button>
              ))}
          </div>
        </div>
        {/* Now Playing */}
        <div
          className="flex items-center gap-4 p-4 border border-zinc-800 rounded-xl bg-zinc-900/50 cursor-pointer"
          onClick={isPlaying ? handleStop : handlePlay}
        >
          <div className="w-14 h-14 bg-zinc-800 rounded-lg flex items-center justify-center flex-shrink-0">
            {isPlaying && hasTracks ? (
              <Pause className="w-6 h-6 text-green-500" />
            ) : (
              <Play className="w-6 h-6 text-zinc-600" />
            )}
          </div>
          <div className="flex-1 min-w-0">
            {track && hasTracks ? (
              <>
                <div className="font-medium truncate">{track.title}</div>
                <div className="text-sm text-zinc-400 truncate">
                  {track.artist || t("jukebox.unknown")}
                </div>
                <div className="text-xs text-zinc-500 tabular-nums">
                  {isPlaying ? `-${formatDuration(remaining)}` : formatDuration(duration)}
                </div>
              </>
            ) : (
              <div className="text-zinc-500">{t("jukebox.nothingPlaying")}</div>
            )}
          </div>
        </div>

        {/* Controls */}
        <div className="flex items-center gap-2 justify-center">
          <button
            onClick={handlePrev}
            className="p-2 text-zinc-400 hover:text-white cursor-pointer"
          >
            <SkipBack className="w-5 h-5" />
          </button>
          <button
            onClick={handleNext}
            className="p-2 text-zinc-400 hover:text-white cursor-pointer"
          >
            <SkipForward className="w-5 h-5" />
          </button>
          <button onClick={handleMode} className="p-2 cursor-pointer" title={modeLabel}>
            <ModeIcon
              className={`w-5 h-5 ${playMode === "normal" ? "text-zinc-500" : "text-green-500"}`}
            />
          </button>
          <div className="flex items-center gap-1 ml-4">
            <input
              type="range"
              min="0"
              max="1"
              step="0.01"
              value={volume}
              onChange={(e) => handleVol(parseFloat(e.target.value))}
              onMouseUp={(e) => handleVolCommit(parseFloat((e.target as HTMLInputElement).value))}
              onTouchEnd={(e) => handleVolCommit(parseFloat((e.target as HTMLInputElement).value))}
              className="w-24 accent-green-500"
            />
            <span className="text-xs text-zinc-500 w-8">{Math.round(volume * 100)}%</span>
          </div>
        </div>

        {showSettings && id && (
          <PathMappingPanel jukeboxId={id} onClose={() => setShowSettings(false)} />
        )}
      </div>

      {/* Queue / Lyrics */}
      <div className="px-6">
        <div className="flex items-center justify-between mb-2">
          <div className="flex items-center gap-4">
            <button
              onClick={() => setTab("queue")}
              className={`text-sm cursor-pointer transition-colors ${
                tab === "queue" ? "text-white font-medium" : "text-zinc-500 hover:text-zinc-300"
              }`}
            >
              {t("jukebox.queue")} ({queue.length})
            </button>
            <button
              onClick={() => setTab("lyrics")}
              className={`text-sm cursor-pointer transition-colors ${
                tab === "lyrics" ? "text-white font-medium" : "text-zinc-500 hover:text-zinc-300"
              }`}
            >
              {t("jukebox.lyrics")}
            </button>
          </div>
          <div className="flex items-center gap-3">
            <button
              onClick={() => setShowPicker(true)}
              className="text-xs text-zinc-500 hover:text-green-400 flex items-center gap-1 cursor-pointer"
            >
              <Plus className="w-3 h-3" />
              {t("jukebox.selectSong")}
            </button>
            <button
              onClick={handlePushQueue}
              disabled={pushing || ps.queue.length === 0}
              className="text-xs text-zinc-500 hover:text-green-400 flex items-center gap-1 cursor-pointer disabled:opacity-30"
            >
              {pushing ? (
                <Loader2 className="w-3 h-3 animate-spin" />
              ) : (
                <ArrowUpFromLine className="w-3 h-3" />
              )}
              {t("jukebox.push")}
            </button>
            <button
              onClick={handleClear}
              className="text-xs text-zinc-500 hover:text-red-400 cursor-pointer"
            >
              {t("jukebox.clear")}
            </button>
          </div>
        </div>

        {tab === "queue" ? (
          <div className="space-y-0.5 border border-zinc-800 rounded-lg">
            {queue.length === 0 && (
              <div className="text-center py-12 text-sm text-zinc-600">
                {t("jukebox.queueEmptyHint")}
              </div>
            )}
            {queue.map((tid: string, i: number) => {
              const isCurrent = i === queueIdx && isPlaying;
              const qt = queueTracks[tid];
              const displayTitle =
                isCurrent && track ? track.title : qt?.title || tid.substring(0, 12) + "...";
              const displayAlbum = qt?.albums?.[0]?.title || qt?.album || "";
              const albumLink = qt?.albums?.[0]?.id ? `/albums/${qt.albums[0].id}` : "";
              return (
                <div
                  key={tid + i}
                  onClick={() => {
                    if (!id) return;
                    api.jukebox.play(id, tid).then((r) => r && setStatus(r));
                  }}
                  className={`flex items-center gap-3 px-3 py-2 text-sm cursor-pointer transition-colors ${
                    isCurrent
                      ? "bg-green-600/10 text-green-400"
                      : "text-zinc-400 hover:bg-zinc-800/50"
                  }`}
                >
                  <span className="w-6 text-zinc-600 text-right text-xs">{i + 1}</span>
                  <div className="flex-1 min-w-0">
                    <div
                      className={`flex items-center gap-2 ${isCurrent ? "text-green-400" : "text-white"}`}
                    >
                      <span className="truncate min-w-0">{displayTitle}</span>
                      {qt && <HeatBadge heat={qt.heat} />}
                    </div>
                    {(qt?.artists || displayAlbum) && (
                      <div className="text-xs text-zinc-500 truncate">
                        {qt?.artists ? <ArtistLink artists={qt.artists} /> : null}
                        {qt?.artists && displayAlbum ? " · " : ""}
                        {albumLink ? (
                          <Link
                            to={albumLink}
                            className="hover:text-white transition-colors"
                            onClick={(e) => e.stopPropagation()}
                          >
                            {displayAlbum}
                          </Link>
                        ) : (
                          displayAlbum || ""
                        )}
                      </div>
                    )}
                  </div>
                  {isCurrent && <Play className="w-3 h-3 text-green-500 flex-shrink-0" />}
                  <button
                    onClick={(e) => {
                      e.stopPropagation();
                      if (!id) return;
                      api.jukebox.removeFromQueue(id, i).then((r) => r && setStatus(r));
                    }}
                    className="text-zinc-600 hover:text-red-400 cursor-pointer flex-shrink-0"
                  >
                    <Trash2 className="w-3 h-3" />
                  </button>
                </div>
              );
            })}
          </div>
        ) : (
          <div
            ref={lyricsScrollRef}
            className="border border-zinc-800 rounded-lg overflow-y-auto"
            style={{ maxHeight: "calc(100vh - 420px)", minHeight: 240 }}
          >
            {lrcLines.length > 0 ? (
              <div className="py-32">
                {lrcLines.map((line, i) => (
                  <div
                    key={i}
                    data-current={i === currentLineIdx}
                    className={`px-6 py-1.5 text-center text-sm transition-colors ${
                      i === currentLineIdx
                        ? "text-green-400 font-semibold"
                        : "text-zinc-500 hover:text-zinc-300"
                    }`}
                  >
                    {line.text}
                  </div>
                ))}
              </div>
            ) : lyrics ? (
              <div className="p-6 text-sm text-zinc-400 whitespace-pre-wrap leading-relaxed">
                {lyrics}
              </div>
            ) : (
              <div className="text-center py-12 text-sm text-zinc-600">
                {track ? t("jukebox.noLyrics") : t("jukebox.nothingPlaying")}
              </div>
            )}
          </div>
        )}
      </div>

      {showPicker && id && (
        <SongPickerModal
          jukeboxId={id}
          queuedIds={queuedIds}
          onClose={() => setShowPicker(false)}
          onAdded={handleQueueChanged}
        />
      )}
    </div>
  );
}

function PathMappingPanel({ jukeboxId, onClose }: { jukeboxId: string; onClose: () => void }) {
  const { t } = useTranslation();
  const { libraries } = useLibrary();
  const [mapping, setMapping] = useState<Record<string, string>>({});
  const [saving, setSaving] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [editing, setEditing] = useState<string | null>(null);
  const [error, setError] = useState<unknown>();

  useEffect(() => {
    api.jukebox
      .get(jukeboxId)
      .then((j: any) => {
        const m: Record<string, string> = j.path_mapping || {};
        const clean: Record<string, string> = {};
        for (const [k, v] of Object.entries(m)) {
          if (typeof v === "string" && v.trim()) clean[k] = v.trim();
        }
        setMapping(clean);
        setLoaded(true);
      })
      .catch(setError);
  }, [jukeboxId]);

  const handleSave = async () => {
    setSaving(true);
    setError(undefined);
    try {
      const clean: Record<string, string> = {};
      for (const [k, v] of Object.entries(mapping)) {
        if (v.trim()) clean[k] = v.trim();
      }
      await api.jukebox.updateSettings(jukeboxId, { path_mapping: clean });
    } catch (err) {
      setError(err);
    } finally {
      setSaving(false);
    }
  };

  const paths = libraries.map((l) => ({
    name: l.name,
    id: l.id,
    src: l.path,
    dest: mapping[l.id] || "",
  }));

  return (
    <div className="border border-zinc-800 rounded-xl p-4 space-y-3 bg-zinc-900/50 mb-4">
      {error != null && (
        <p role="alert" className="text-sm text-red-400">
          {translateApiError(t, error)}
        </p>
      )}
      <div className="flex items-center justify-between">
        <h3 className="text-sm font-semibold text-zinc-300">{t("jukebox.pathMapping")}</h3>
        <div className="flex gap-2">
          <button
            onClick={handleSave}
            disabled={saving}
            className="text-xs text-zinc-400 hover:text-green-400 cursor-pointer disabled:opacity-30"
          >
            {saving ? t("jukebox.saving") : t("jukebox.save")}
          </button>
          <button
            onClick={onClose}
            className="text-xs text-zinc-500 hover:text-white cursor-pointer"
          >
            {t("jukebox.close")}
          </button>
        </div>
      </div>

      <div className="space-y-2 max-h-48 overflow-y-auto">
        {!loaded ? (
          <div className="text-center py-4 text-sm text-zinc-500">{t("common.loading")}</div>
        ) : paths.length === 0 ? (
          <div className="text-center py-4 text-sm text-zinc-500">
            {t("jukebox.noLibrariesFound")}
          </div>
        ) : (
          paths.map((p) => (
            <div key={p.id} className="border border-zinc-800 rounded-lg px-3 py-2">
              <div className="text-sm font-bold text-zinc-300 mb-1">{p.name}</div>
              <div className="flex items-center gap-1 text-sm flex-wrap">
                {editing === p.id ? (
                  <>
                    <span className="text-zinc-300">{p.src}</span>
                    <span className="text-zinc-600">⇒</span>
                    <input
                      value={mapping[p.id] || ""}
                      onChange={(e) => {
                        const v = e.target.value;
                        setMapping((prev) => {
                          const next = { ...prev };
                          if (v) next[p.id] = v;
                          else delete next[p.id];
                          return next;
                        });
                      }}
                      onBlur={() => setEditing(null)}
                      onKeyDown={(e) => e.key === "Enter" && setEditing(null)}
                      placeholder="/mnt/remote/path"
                      className="bg-zinc-800 border border-zinc-600 rounded px-2 py-0.5 text-sm text-white flex-1 min-w-0 focus:outline-none focus:border-green-500"
                      autoFocus
                    />
                  </>
                ) : p.dest ? (
                  <button
                    onClick={() => setEditing(p.id)}
                    className="text-left text-zinc-300 hover:text-green-400 transition-colors cursor-pointer w-full"
                  >
                    <span>{p.src}</span>
                    <span className="text-zinc-600 mx-1">⇒</span>
                    <span className="text-green-400">{p.dest}</span>
                  </button>
                ) : (
                  <button
                    onClick={() => setEditing(p.id)}
                    className="text-left text-zinc-500 hover:text-zinc-300 transition-colors cursor-pointer w-full"
                  >
                    {p.src}
                  </button>
                )}
              </div>
            </div>
          ))
        )}
      </div>
    </div>
  );
}

type PickerTrack = {
  id: string;
  title: string;
  duration?: number;
  heat?: number;
  artists?: TrackArtist[];
  albums?: { id?: string; title?: string }[];
};

function SongPickerModal({
  jukeboxId,
  queuedIds,
  onClose,
  onAdded,
}: {
  jukeboxId: string;
  queuedIds: Set<string>;
  onClose: () => void;
  onAdded: () => Promise<void>;
}) {
  const { t } = useTranslation();
  const [query, setQuery] = useState("");
  const [debouncedQuery, setDebouncedQuery] = useState("");
  const [page, setPage] = useState(1);
  const [items, setItems] = useState<PickerTrack[]>([]);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(false);
  const [adding, setAdding] = useState<string | null>(null);
  const [addFailed, setAddFailed] = useState(false);
  const perPage = 10;

  useEffect(() => {
    const trimmed = query.trim();
    if (trimmed === debouncedQuery) return;
    const h = setTimeout(() => {
      setDebouncedQuery(trimmed);
      setPage(1);
    }, 300);
    return () => clearTimeout(h);
  }, [query, debouncedQuery]);

  useEffect(() => {
    let cancelled = false;
    setLoading(true);
    const params: Record<string, string> = {
      page: String(page),
      per_page: String(perPage),
      sort: "heat",
    };
    if (debouncedQuery) params.q = debouncedQuery;
    api.data
      .tracksQuery(params)
      .then((d) => {
        if (cancelled) return;
        setItems(d.items || []);
        setTotal(d.total || 0);
      })
      .catch(() => {})
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [debouncedQuery, page]);

  const totalPages = Math.max(1, Math.ceil(total / perPage));

  const handleAdd = async (trackId: string) => {
    if (adding || queuedIds.has(trackId)) return;
    setAdding(trackId);
    setAddFailed(false);
    try {
      await api.jukebox.queue(jukeboxId, [trackId]);
      await onAdded();
    } catch {
      setAddFailed(true);
    } finally {
      setAdding(null);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm"
      onClick={onClose}
    >
      <div
        className="bg-zinc-900 border border-zinc-700 rounded-xl w-[560px] h-[740px] max-w-[90vw] max-h-[calc(100dvh-2rem)] shadow-xl flex flex-col"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between p-4 border-b border-zinc-800">
          <h2 className="text-lg font-bold">{t("jukebox.selectSong")}</h2>
          <button onClick={onClose} className="text-zinc-500 hover:text-white cursor-pointer">
            <X className="w-5 h-5" />
          </button>
        </div>

        <div className="p-4">
          <div className="relative">
            <Search className="absolute left-3 top-1/2 -translate-y-1/2 w-4 h-4 text-zinc-500" />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={t("jukebox.searchSongs")}
              autoFocus
              className="w-full pl-9 pr-3 py-2 text-sm bg-zinc-800 text-white rounded-lg border border-zinc-700 outline-none focus:border-green-500 placeholder-zinc-500"
            />
          </div>
        </div>

        <div className="min-h-0 flex-1 overflow-y-auto px-4 pb-2">
          {loading && items.length === 0 ? (
            <div className="flex items-center justify-center py-12">
              <Loader2 className="w-5 h-5 animate-spin text-zinc-500" />
            </div>
          ) : items.length === 0 ? (
            <div className="text-center py-12 text-sm text-zinc-600">{t("jukebox.noSongs")}</div>
          ) : (
            <div className="space-y-0.5">
              {items.map((item) => {
                const queued = queuedIds.has(item.id);
                const album = item.albums?.[0]?.title || "";
                return (
                  <div
                    key={item.id}
                    className="flex items-center gap-3 px-3 py-2 rounded-lg hover:bg-zinc-800/50"
                  >
                    <div className="flex-1 min-w-0">
                      <div className="flex items-center gap-2 text-sm text-white">
                        <span className="truncate min-w-0">{item.title}</span>
                        {item.heat !== undefined && <HeatBadge heat={item.heat} />}
                      </div>
                      {(item.artists?.length || album) && (
                        <div className="text-xs text-zinc-500 truncate">
                          {performerNames(item.artists)}
                          {item.artists?.length && album ? " · " : ""}
                          {album}
                        </div>
                      )}
                    </div>
                    {queued ? (
                      <span className="flex items-center gap-1 text-xs text-green-500 flex-shrink-0">
                        <Check className="w-3.5 h-3.5" />
                        {t("jukebox.added")}
                      </span>
                    ) : (
                      <button
                        onClick={() => handleAdd(item.id)}
                        disabled={adding !== null}
                        className="text-xs text-zinc-400 hover:text-green-400 flex items-center gap-1 cursor-pointer disabled:opacity-30 flex-shrink-0"
                      >
                        {adding === item.id ? (
                          <Loader2 className="w-3.5 h-3.5 animate-spin" />
                        ) : (
                          <Plus className="w-3.5 h-3.5" />
                        )}
                        {t("jukebox.add")}
                      </button>
                    )}
                  </div>
                );
              })}
            </div>
          )}
        </div>

        <div className="flex items-center justify-between p-4 border-t border-zinc-800 text-sm text-zinc-500">
          <button
            onClick={() => setPage((p) => Math.max(1, p - 1))}
            disabled={page <= 1}
            className="flex items-center gap-1 hover:text-white cursor-pointer disabled:opacity-30 disabled:cursor-default"
          >
            <ChevronLeft className="w-4 h-4" />
            {t("jukebox.prev")}
          </button>
          <span className="text-center tabular-nums">
            {addFailed ? (
              <span role="alert" className="text-xs text-red-400">
                {t("trackTable.queueFailed")}
              </span>
            ) : (
              `${page} / ${totalPages}`
            )}
          </span>
          <button
            onClick={() => setPage((p) => Math.min(totalPages, p + 1))}
            disabled={page >= totalPages}
            className="flex items-center gap-1 hover:text-white cursor-pointer disabled:opacity-30 disabled:cursor-default"
          >
            {t("jukebox.next")}
            <ChevronRight className="w-4 h-4" />
          </button>
        </div>
      </div>
    </div>
  );
}
