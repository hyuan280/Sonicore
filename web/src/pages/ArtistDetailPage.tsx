import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useParams } from "react-router-dom";
import { api } from "../api/client";
import { usePlayer, type PlayerTrack } from "../stores/player";
import { Play, Mic2 } from "lucide-react";
import { coverImageUrl } from "../lib/utils";
import TrackTable, { type TrackRow } from "../components/TrackTable";
import { useTrackSort } from "../hooks/useTrackSort";
import { usePerPage } from "../hooks/usePerPage";
import { ERROR_CODES, translateApiError, type ApiError } from "../i18n/errorCodes";
import type { ArtistDetails, ArtistDetailTrack } from "../types";

const roleLabels: Record<string, string> = {
  performer: "Singer",
  composer: "Composer",
  lyricist: "Lyricist",
  arranger: "Arranger",
  album_artist: "Album Artist",
  producer: "Producer",
  conductor: "Conductor",
  remixer: "Remixer",
};

function toPlayerTrack(track: ArtistDetailTrack): PlayerTrack {
  return { ...track, suffix: track.file_format || "mp3" };
}

export default function ArtistDetailPage() {
  const { artistId } = useParams();
  return artistId ? <ArtistDetail key={artistId} artistId={artistId} /> : null;
}

function ArtistDetail({ artistId }: { artistId: string }) {
  const { t } = useTranslation();
  const player = usePlayer();
  const [artist, setArtist] = useState<ArtistDetails | null>(null);
  const [rawTracks, setRawTracks] = useState<ArtistDetailTrack[]>([]);
  const [multi, setMulti] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  const [page, setPage] = useState(1);
  const [sort, setSort] = useTrackSort();
  const [perPage, setPerPage] = usePerPage("tracks", 20);
  const [total, setTotal] = useState(0);
  const [loading, setLoading] = useState(true);
  const [detailRefresh, setDetailRefresh] = useState(0);
  const [loadFailed, setLoadFailed] = useState(false);
  const [playError, setPlayError] = useState<string | null>(null);
  const [preparingQueue, setPreparingQueue] = useState(false);
  const queueRequest = useRef<AbortController | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    api.data
      .artist(artistId, page, perPage, signal, sort)
      .then((data) => {
        if (signal.aborted) return;
        setArtist(data.artist);
        setTotal(data.total);
        const lastPage = Math.max(1, Math.ceil(data.total / perPage));
        if (page > lastPage) {
          setPage(lastPage);
          return;
        }
        setRawTracks(data.tracks ?? []);
        setLoading(false);
      })
      .catch(() => {
        if (signal.aborted) return;
        setLoadFailed(true);
        setLoading(false);
      });
    return () => controller.abort();
  }, [artistId, page, perPage, detailRefresh, sort]);

  useEffect(() => () => queueRequest.current?.abort(), []);

  const playAll = async () => {
    if (queueRequest.current || loading || total === 0) return;
    const controller = new AbortController();
    const { signal } = controller;
    const intent = player.beginPlaybackIntent();
    const isCurrent = () => !signal.aborted && usePlayer.getState().playbackIntent === intent;
    queueRequest.current = controller;
    setPreparingQueue(true);
    setPlayError(null);
    const handleEmptyQueue = () => {
      setTotal(0);
      setRawTracks([]);
      setSelected(new Set());
      setPlayError(t("errors.common.NO_PLAYABLE_TRACKS"));
      setLoading(true);
      setLoadFailed(false);
      setPage(1);
      setDetailRefresh((value) => value + 1);
    };
    try {
      const { tracks } = await api.data.artistQueue(artistId, signal, sort);
      // A newer playback action (including one in the player queue) takes priority.
      if (!isCurrent()) return;
      if (tracks.length === 0) {
        handleEmptyQueue();
        return;
      }
      player.setQueue(tracks, 0);
    } catch (err) {
      if (!isCurrent()) return;
      const code = (err as ApiError | undefined)?.code;
      if (code === ERROR_CODES.NO_PLAYABLE_TRACKS) {
        handleEmptyQueue();
      } else {
        setPlayError(code === undefined ? t("common.errorLoadingPage") : translateApiError(t, err));
      }
    } finally {
      if (queueRequest.current === controller) {
        queueRequest.current = null;
        if (!signal.aborted) setPreparingQueue(false);
      }
    }
  };

  const playPageTrack = (index: number) => {
    if (!rawTracks[index]) return;
    queueRequest.current?.abort();
    queueRequest.current = null;
    setPreparingQueue(false);
    setPlayError(null);
    player.setQueue(rawTracks.map(toPlayerTrack), index);
  };

  const changePage = (nextPage: number, nextPerPage = perPage) => {
    if (nextPage === page && nextPerPage === perPage) return;
    setLoading(true);
    setLoadFailed(false);
    setRawTracks([]);
    setSelected(new Set());
    setPage(nextPage);
    setPerPage(nextPerPage);
  };

  const allRows: TrackRow[] = rawTracks.map((t) => ({
    id: t.id,
    title: t.title,
    duration: t.duration,
    suffix: t.file_format || "mp3",
    cover_image_id: t.cover_image_id,
    heat: t.heat,
    artists: t.artists,
    albums: t.albums,
    versions: t.versions,
  }));

  const toggleSelect = (id: string) => {
    setSelected((prev) => {
      const n = new Set(prev);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });
  };

  if (!artist) {
    return (
      <div className="p-6 text-zinc-500">
        {t(loadFailed ? "common.errorLoadingPage" : "common.loading")}
      </div>
    );
  }

  let emptyTextKey = "trackTable.noTracksArtist";
  if (loadFailed) {
    emptyTextKey = "common.errorLoadingPage";
  } else if (loading) {
    emptyTextKey = "common.loading";
  }

  return (
    <div>
      <TrackTable
        tracks={allRows}
        showArtist={false}
        header={
          <div className="flex gap-6 pb-2">
            <div className="w-48 h-48 rounded-full bg-zinc-800 flex-shrink-0 flex items-center justify-center overflow-hidden">
              {artist.cover_image_id ? (
                <img
                  src={coverImageUrl(artist.cover_image_id)}
                  alt={artist.name}
                  className="w-full h-full object-cover"
                  onError={(e) => {
                    (e.target as HTMLImageElement).style.display = "none";
                    (e.target as HTMLImageElement).nextElementSibling?.classList.remove("hidden");
                  }}
                />
              ) : null}
              <Mic2
                className={`w-12 h-12 text-zinc-500 ${artist.cover_image_id ? "hidden" : ""}`}
              />
            </div>
            <div className="flex flex-col justify-end">
              <p className="text-xs uppercase tracking-wider text-zinc-400">{t("artist.label")}</p>
              <h1 className="text-3xl font-bold mt-1">{artist.name}</h1>
              <p className="text-sm text-zinc-500 mt-1">
                {artist.country ? `${artist.country} · ` : ""}
                {(artist.roles || []).map((r) => roleLabels[r] || r).join(" · ")}
                {artist.roles ? " · " : ""}
                {t("artist.tracks", { count: total })}
              </p>
              <button
                className="mt-4 w-fit px-4 py-2 rounded-lg bg-green-600 text-white text-sm font-medium hover:bg-green-500 cursor-pointer flex items-center gap-2 disabled:opacity-50"
                disabled={preparingQueue || loading || total === 0}
                onClick={playAll}
              >
                <Play className="w-4 h-4" />
                {t(preparingQueue ? "common.loading" : "player.playAll")}
              </button>
              {playError && (
                <p role="status" className="mt-2 text-sm text-red-400">
                  {playError}
                </p>
              )}
            </div>
          </div>
        }
        multi={multi}
        selected={selected}
        onMultiToggle={() => {
          setMulti(!multi);
          if (multi) setSelected(new Set());
        }}
        onToggleSelect={toggleSelect}
        onPlay={playPageTrack}
        page={page}
        perPage={perPage}
        total={total}
        onPageChange={changePage}
        sort={sort}
        onSortChange={(value) => {
          queueRequest.current?.abort();
          queueRequest.current = null;
          setPreparingQueue(false);
          setLoading(true);
          setLoadFailed(false);
          setRawTracks([]);
          setSelected(new Set());
          setPage(1);
          setSort(value);
        }}
        onPerPageChange={(value) => changePage(1, value)}
        currentTrackId={player.track?.id ?? null}
        emptyText={t(emptyTextKey)}
      />
    </div>
  );
}
