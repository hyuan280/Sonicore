import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { api } from "../api/client";
import { usePlayer, type PlayerTrack } from "../stores/player";
import { Button } from "../components/ui/button";
import { Play, X } from "lucide-react";
import TrackTable, { type TrackRow } from "../components/TrackTable";
import { useTrackSort } from "../hooks/useTrackSort";
import { usePerPage } from "../hooks/usePerPage";

export default function FavoritesPage() {
  const { t } = useTranslation();
  const player = usePlayer();
  const [records, setRecords] = useState<any[]>([]);
  const [page, setPage] = useState(1);
  const [sort, setSort] = useTrackSort();
  const [perPage, setPerPage] = usePerPage("tracks", 20);
  const [total, setTotal] = useState(0);
  const [searchQ, setSearchQ] = useState("");
  const [query, setQuery] = useState("");
  const [loadStatus, setLoadStatus] = useState<"loading" | "ready" | "failed">("loading");
  const [retry, setRetry] = useState(0);
  const [multi, setMulti] = useState(false);
  const [selected, setSelected] = useState<Set<string>>(new Set());
  useEffect(() => {
    const nextQuery = searchQ.trim();
    if (nextQuery === query) return;
    const timer = setTimeout(() => {
      setQuery(nextQuery);
      setPage(1);
    }, 500);
    return () => clearTimeout(timer);
  }, [searchQ, query]);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    setLoadStatus("loading");
    setRecords([]);
    setSelected(new Set());
    api.user
      .favorites("track", page, perPage, { q: query, sort, signal })
      .then((data) => {
        if (signal.aborted) return;
        setRecords(data.items ?? []);
        setTotal(data.total ?? 0);
        setLoadStatus("ready");
      })
      .catch(() => {
        if (signal.aborted) return;
        setTotal(0);
        setLoadStatus("failed");
      });
    return () => controller.abort();
  }, [page, perPage, query, sort, retry]);

  const tracks: TrackRow[] = records.map((h) => ({
    id: h.item_id,
    title: h.title || t("common.unknown"),
    duration: h.duration || 0,
    suffix: h.suffix || "mp3",
    cover_image_id: h.cover_image_id,
    heat: h.heat,
    artists: h.artists,
    albums: h.albums,
    versions: h.versions,
  }));

  const playCurrentPage = () => {
    const ptracks: PlayerTrack[] = records.map((h) => ({
      id: h.item_id,
      title: h.title || t("common.unknown"),
      duration: h.duration || 0,
      suffix: h.suffix || "mp3",
      cover_image_id: h.cover_image_id,
      artists: h.artists,
      albums: h.albums,
    }));
    if (ptracks.length > 0) player.setQueue(ptracks, 0);
  };

  const playTrack = (h: any) => {
    const track: PlayerTrack = {
      id: h.item_id,
      title: h.title || t("common.unknown"),
      duration: h.duration || 0,
      suffix: h.suffix || "mp3",
      cover_image_id: h.cover_image_id,
      artists: h.artists,
      albums: h.albums,
    };
    const existingIdx = player.queue.findIndex((t) => t.id === track.id);
    if (existingIdx >= 0) {
      player.playIndex(existingIdx);
      return;
    }
    const newIdx = player.queue.length;
    player.addToQueue([track]);
    player.playIndex(newIdx);
  };

  const toggleSelect = (id: string) => {
    setSelected((prev) => {
      const n = new Set(prev);
      if (n.has(id)) n.delete(id);
      else n.add(id);
      return n;
    });
  };

  return (
    <div>
      <TrackTable
        tracks={tracks}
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
        multi={multi}
        selected={selected}
        onMultiToggle={() => {
          setMulti(!multi);
          if (multi) setSelected(new Set());
        }}
        onToggleSelect={toggleSelect}
        onPlay={(i) => {
          const h = records.find((r) => r.item_id === tracks[i]?.id);
          if (h) playTrack(h);
        }}
        currentTrackId={player.track?.id ?? null}
        header={
          <div className="relative flex items-center">
            <div className="shrink-0">
              <h1 className="text-2xl font-bold">{t("nav.favorites")}</h1>
            </div>
            <div className="absolute left-1/2 -translate-x-1/2 w-full max-w-[60%] min-w-[200px] px-4">
              <input
                type="text"
                placeholder={t("search.searchFavorites")}
                value={searchQ}
                onChange={(e) => {
                  setSearchQ(e.target.value);
                }}
                className="w-full px-3 py-1.5 pr-8 text-sm bg-zinc-800 text-zinc-300 border-none outline-none placeholder-zinc-500"
              />
              {searchQ && (
                <button
                  onClick={() => {
                    setSearchQ("");
                  }}
                  className="absolute right-5 top-1/2 -translate-y-1/2 p-1 text-zinc-500 hover:text-white cursor-pointer"
                >
                  <X className="w-4 h-4" />
                </button>
              )}
            </div>
            <div className="flex-1" />
            <Button
              size="sm"
              onClick={playCurrentPage}
              disabled={loadStatus !== "ready" || records.length === 0}
              className="shrink-0 disabled:cursor-not-allowed disabled:hover:bg-green-600"
            >
              <Play className="w-4 h-4 mr-1" />
              {t("player.playCurrentPage")}
            </Button>
          </div>
        }
        emptyText={
          loadStatus === "failed" ? (
            <span role="status" className="inline-flex items-center gap-2 text-red-400">
              {t("common.errorLoadingPage")}
              <Button size="sm" variant="ghost" onClick={() => setRetry((value) => value + 1)}>
                {t("common.retry")}
              </Button>
            </span>
          ) : (
            t(loadStatus === "loading" ? "common.loading" : "trackTable.noFavoritesYet")
          )
        }
      />
    </div>
  );
}
