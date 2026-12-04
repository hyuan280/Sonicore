import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Link, useParams } from "react-router-dom";
import { ROUTES } from "../lib/constants";
import { api } from "../api/client";
import { usePlayer } from "../stores/player";
import { Button } from "../components/ui/button";
import { Play, Disc3 } from "lucide-react";
import { coverImageUrl } from "../lib/utils";
import TrackTable, { type TrackRow } from "../components/TrackTable";
import { useTrackSort } from "../hooks/useTrackSort";
import { usePerPage } from "../hooks/usePerPage";
import type { AlbumDetail } from "../types";

export default function AlbumDetailPage() {
  const { albumId } = useParams();
  return albumId ? <AlbumDetails key={albumId} albumId={albumId} /> : null;
}

function AlbumDetails({ albumId }: { albumId: string }) {
  const { t } = useTranslation();
  const player = usePlayer();
  const [album, setAlbum] = useState<AlbumDetail | null>(null);
  const [tracks, setTracks] = useState<TrackRow[]>([]);
  const [page, setPage] = useState(1);
  const [sort, setSort] = useTrackSort();
  const [perPage, setPerPage] = usePerPage("tracks", 20);
  const [total, setTotal] = useState(0);
  const [loadStatus, setLoadStatus] = useState<"loading" | "ready" | "failed">("loading");
  const [retry, setRetry] = useState(0);
  const [multi, setMulti] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());

  useEffect(() => {
    const controller = new AbortController();
    setLoadStatus("loading");
    setTracks([]);
    setSelected(new Set());
    api.data
      .album(albumId, page, perPage, sort, controller.signal)
      .then((d) => {
        if (controller.signal.aborted) return;
        const items: TrackRow[] = (d.tracks ?? []).map((t) => ({
          id: t.id,
          title: t.title,
          duration: t.duration,
          suffix: t.file_format || "mp3",
          cover_image_id: t.cover_image_id ?? undefined,
          heat: t.heat,
          artists: t.artists,
          albums: t.albums,
          versions: t.versions,
        }));
        setTracks(items);
        setAlbum(d.album);
        setTotal(d.total);
        setLoadStatus("ready");
      })
      .catch(() => {
        if (controller.signal.aborted) return;
        setTotal(0);
        setLoadStatus("failed");
      });
    return () => controller.abort();
  }, [albumId, page, perPage, sort, retry]);

  const toggleSelect = (id: string) => {
    setSelected((prev) => {
      const n = new Set(prev);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });
  };

  const makePlayerTracks = () =>
    tracks.map((t) => ({
      id: t.id,
      title: t.title,
      duration: t.duration,
      suffix: t.suffix || "mp3",
      cover_image_id: t.cover_image_id,
      artists: t.artists,
      albums: t.albums,
      versions: t.versions,
    }));

  let emptyText: React.ReactNode = t("trackTable.noTracksAlbum");
  if (loadStatus === "loading") {
    emptyText = t("common.loading");
  } else if (loadStatus === "failed") {
    emptyText = (
      <span role="status" className="inline-flex items-center gap-2 text-red-400">
        {t("common.errorLoadingPage")}
        <Button size="sm" variant="ghost" onClick={() => setRetry((value) => value + 1)}>
          {t("common.retry")}
        </Button>
      </span>
    );
  }

  if (!album) return <div className="p-6 text-zinc-500">{emptyText}</div>;

  return (
    <div>
      <TrackTable
        tracks={tracks}
        showAlbum={false}
        header={
          <div className="flex gap-6 pb-2">
            <div className="w-48 h-48 rounded-xl bg-zinc-800 flex-shrink-0 flex items-center justify-center overflow-hidden">
              {album.cover_image_id ? (
                <img
                  src={coverImageUrl(album.cover_image_id, 256)}
                  alt={album.title}
                  className="w-full h-full object-cover"
                  onError={(e) => {
                    (e.target as HTMLImageElement).style.display = "none";
                    (e.target as HTMLImageElement).nextElementSibling?.classList.remove("hidden");
                  }}
                />
              ) : null}
              <Disc3
                className={`w-12 h-12 text-zinc-600 ${album.cover_image_id ? "hidden" : ""}`}
              />
            </div>
            <div className="flex flex-col justify-end">
              <p className="text-xs uppercase tracking-wider text-zinc-400">{t("album.label")}</p>
              <h1 className="text-3xl font-bold mt-1">{album.title}</h1>
              {album.artist && (
                <Link
                  to={`${ROUTES.artists}/${album.artist_id}`}
                  className="text-sm text-zinc-300 mt-1 block hover:text-white transition-colors"
                >
                  {album.artist}
                </Link>
              )}
              <p className="text-sm text-zinc-500 mt-1">
                {album.year || ""}
                {album.country ? ` · ${album.country}` : ""} · {tracks.length} tracks
              </p>
              <Button
                className="mt-4 w-fit"
                disabled={loadStatus !== "ready" || tracks.length === 0}
                onClick={() => {
                  if (tracks.length > 0) player.setQueue(makePlayerTracks(), 0);
                }}
              >
                <Play className="w-4 h-4 mr-2" />
                {t("player.playAll")}
              </Button>
            </div>
          </div>
        }
        onPlay={(i) => player.setQueue(makePlayerTracks(), i)}
        currentTrackId={player.track?.id ?? null}
        multi={multi}
        selected={selected}
        onMultiToggle={() => {
          setMulti(!multi);
          if (multi) setSelected(new Set());
        }}
        onToggleSelect={toggleSelect}
        page={page}
        perPage={perPage}
        total={total}
        onPageChange={setPage}
        sort={sort}
        onSortChange={(value) => {
          setPage(1);
          setSort(value);
        }}
        onPerPageChange={(val) => {
          setPerPage(val);
          setPage(1);
        }}
        emptyText={emptyText}
      />
    </div>
  );
}
