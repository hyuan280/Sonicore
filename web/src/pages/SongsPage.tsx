import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { api } from "../api/client";
import { usePlayer } from "../stores/player";
import { Play, X } from "lucide-react";
import { Button } from "../components/ui/button";
import TrackTable, { type TrackRow } from "../components/TrackTable";
import { useTrackSort } from "../hooks/useTrackSort";
import { usePerPage } from "../hooks/usePerPage";
import { useTrackSelection } from "../hooks/useTrackSelection";
import { useScan } from "../stores/scan";

export default function SongsPage() {
  const player = usePlayer();
  const scanRevision = useScan((s) => s.revision);
  const [tracks, setTracks] = useState<TrackRow[]>([]);
  const [page, setPage] = useState(1);
  const [perPage, setPerPage] = usePerPage("tracks", 20);
  const { t } = useTranslation();
  const [total, setTotal] = useState(0);
  const [searchQ, setSearchQ] = useState("");
  const [query, setQuery] = useState("");
  const [sort, setSort] = useTrackSort();
  const [loadStatus, setLoadStatus] = useState<"loading" | "ready" | "failed">("loading");
  const [retry, setRetry] = useState(0);
  const { multi, selected, onMultiToggle, onSelectRows, clearSelection } = useTrackSelection();
  const [selectionRevision, setSelectionRevision] = useState(scanRevision);
  if (selectionRevision !== scanRevision) {
    // A scan can delete tracks whose selected rows are cached from other pages.
    setSelectionRevision(scanRevision);
    clearSelection();
  }
  useEffect(() => {
    const nextQuery = searchQ.trim();
    if (nextQuery === query) return;
    const timer = setTimeout(() => {
      clearSelection();
      setQuery(nextQuery);
      setPage(1);
    }, 500);
    return () => clearTimeout(timer);
  }, [searchQ, query, clearSelection]);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    const params: Record<string, string> = { page: String(page), per_page: String(perPage) };
    if (query) params.q = query;
    if (sort) params.sort = sort;

    setLoadStatus("loading");
    setTracks([]);
    api.data
      .tracksQuery(params, signal)
      .then((data) => {
        if (signal.aborted) return;
        setTracks(data.items ?? []);
        setTotal(data.total ?? 0);
        setLoadStatus("ready");
      })
      .catch(() => {
        if (!signal.aborted) setLoadStatus("failed");
      });
    return () => controller.abort();
  }, [page, perPage, query, sort, scanRevision, retry]);

  return (
    <div>
      <TrackTable
        tracks={tracks}
        header={
          <div className="relative flex items-center">
            <div className="shrink-0">
              <h1 className="text-2xl font-bold">{t("nav.songs")}</h1>
            </div>
            <div className="absolute left-1/2 -translate-x-1/2 w-full max-w-[60%] min-w-[200px] px-4">
              <input
                type="text"
                placeholder={t("search.searchSongs")}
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
              disabled={loadStatus !== "ready" || tracks.length === 0}
              onClick={() =>
                player.setQueue(
                  tracks.map((t) => ({
                    id: t.id,
                    title: t.title,
                    duration: t.duration,
                    suffix: t.suffix || "mp3",
                    cover_image_id: t.cover_image_id,
                    artists: t.artists,
                    albums: t.albums,
                    versions: t.versions,
                  })),
                  0,
                )
              }
              size="sm"
              className="shrink-0 disabled:cursor-not-allowed disabled:hover:bg-green-600"
            >
              <Play className="w-4 h-4 mr-1" />
              {t("player.playCurrentPage")}
            </Button>
          </div>
        }
        onPlay={(i) =>
          player.setQueue(
            tracks.map((t) => ({
              id: t.id,
              title: t.title,
              duration: t.duration,
              suffix: t.suffix || "mp3",
              cover_image_id: t.cover_image_id,
              artists: t.artists,
              albums: t.albums,
              versions: t.versions,
            })),
            i,
          )
        }
        currentTrackId={player.track?.id ?? null}
        multi={multi}
        selected={selected}
        onMultiToggle={onMultiToggle}
        onSelectRows={onSelectRows}
        page={page}
        perPage={perPage}
        total={total}
        onPageChange={setPage}
        sort={sort}
        onSortChange={(value) => {
          setSort(value);
          setPage(1);
        }}
        onPerPageChange={(val) => {
          setPerPage(val);
          setPage(1);
        }}
        emptyText={
          loadStatus === "failed" ? (
            <span role="status" className="inline-flex items-center gap-2 text-red-400">
              {t("common.errorLoadingPage")}
              <Button size="sm" variant="ghost" onClick={() => setRetry((value) => value + 1)}>
                {t("common.retry")}
              </Button>
            </span>
          ) : (
            t(loadStatus === "loading" ? "common.loading" : "trackTable.noSongsFound")
          )
        }
      />
    </div>
  );
}
