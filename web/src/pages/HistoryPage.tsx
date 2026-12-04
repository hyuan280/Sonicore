import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { usePlayer, type PlayerTrack } from "../stores/player";
import { api } from "../api/client";
import { Button } from "../components/ui/button";
import { Play, Trash2, X } from "lucide-react";
import TrackTable, { type TrackRow, type ReportActionError } from "../components/TrackTable";
import { useTrackSort } from "../hooks/useTrackSort";
import { usePerPage } from "../hooks/usePerPage";
import { useTrackSelection } from "../hooks/useTrackSelection";

export default function HistoryPage() {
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
  const { multi, selected, onMultiToggle, onSelectRows, clearSelection, removeSelection } =
    useTrackSelection();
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
    setLoadStatus("loading");
    setRecords([]);
    api.user
      .history(page, perPage, { q: query, sort, signal })
      .then((data) => {
        if (signal.aborted) return;
        setTotal(data.total);
        const lastPage = Math.max(1, Math.ceil(data.total / perPage));
        if (page > lastPage) {
          setPage(lastPage);
          return;
        }
        setRecords(data.items ?? []);
        setLoadStatus("ready");
      })
      .catch(() => {
        if (!signal.aborted) setLoadStatus("failed");
      });
    return () => controller.abort();
  }, [page, perPage, query, sort, retry]);

  const tracks: TrackRow[] = records.map((h) => ({
    id: h.id,
    trackId: h.track_id,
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
      id: h.track_id,
      title: h.title || t("common.unknown"),
      duration: h.duration || 0,
      suffix: h.suffix || "mp3",
      cover_image_id: h.cover_image_id,
      albums: h.albums,
    }));
    if (ptracks.length > 0) player.setQueue(ptracks, 0);
  };

  const playTrack = (h: any) => {
    const track: PlayerTrack = {
      id: h.track_id,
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

  const deleteItem = async (id: string, report: ReportActionError) => {
    report(null);
    try {
      await api.user.deleteHistoryItems([id]);
    } catch (err) {
      console.warn("[history] delete failed", err);
      report(t("trackTable.deleteFailed"));
      return;
    }
    setRecords((prev) => prev.filter((h) => h.id !== id));
    removeSelection([id]);
    setRetry((value) => value + 1);
  };

  const batchDelete = async (report: ReportActionError) => {
    const ids = [...selected.keys()];
    if (ids.length === 0 || !confirm(t("history.removeEntries", { count: ids.length }))) return;
    report(null);
    try {
      await api.user.deleteHistoryItems(ids);
    } catch (err) {
      console.warn("[history] batch delete failed", err);
      report(t("trackTable.deleteFailed"));
      return;
    }
    setRecords((prev) => prev.filter((h) => !selected.has(h.id)));
    removeSelection(ids);
    setRetry((value) => value + 1);
  };

  let emptyTextKey = "trackTable.noHistoryYet";
  if (loadStatus === "loading") {
    emptyTextKey = "common.loading";
  }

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
        onMultiToggle={onMultiToggle}
        onSelectRows={onSelectRows}
        extraBulkActions={(reportError) => (
          <button
            onClick={() => batchDelete(reportError)}
            className="flex items-center gap-1 px-3 py-1.5 rounded-lg text-sm bg-zinc-800 text-zinc-300 hover:bg-red-400 cursor-pointer"
          >
            <Trash2 className="w-4 h-4" /> {t("trackTable.delete")}
          </button>
        )}
        onPlay={(i) => {
          const h = records.find((r) => r.id === tracks[i]?.id);
          if (h) playTrack(h);
        }}
        currentTrackId={player.track?.id ?? null}
        extraColumnHeader={t("trackTable.playedAt")}
        extraColumn={(row) => {
          const h = records.find((r) => r.id === row.id);
          if (!h?.played_at) return null;
          return (
            <span className="leading-tight">
              <span className="text-zinc-500 text-xs">
                {new Date(h.played_at).toLocaleDateString()}
              </span>
              <br />
              <span className="text-zinc-500 text-[10px]">
                {new Date(h.played_at).toLocaleTimeString([], {
                  hour: "2-digit",
                  minute: "2-digit",
                })}
              </span>
            </span>
          );
        }}
        extraAction={(row, _i, reportError) => (
          <button
            onClick={(e) => {
              e.stopPropagation();
              deleteItem(row.id, reportError);
            }}
            className="text-zinc-500 hover:text-red-400 opacity-0 group-hover:opacity-100 cursor-pointer"
          >
            <Trash2 className="w-4 h-4" />
          </button>
        )}
        emptyText={
          loadStatus === "failed" ? (
            <span role="status" className="inline-flex items-center gap-2 text-red-400">
              {t("common.errorLoadingPage")}
              <Button size="sm" variant="ghost" onClick={() => setRetry((value) => value + 1)}>
                {t("common.retry")}
              </Button>
            </span>
          ) : (
            t(emptyTextKey)
          )
        }
        header={
          <div className="relative flex items-center">
            <div className="shrink-0">
              <h1 className="text-2xl font-bold">{t("nav.history")}</h1>
            </div>
            <div className="absolute left-1/2 -translate-x-1/2 w-full max-w-[60%] min-w-[200px] px-4">
              <input
                type="text"
                placeholder={t("search.searchHistory")}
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
              disabled={records.length === 0}
              className="shrink-0 disabled:cursor-not-allowed disabled:hover:bg-green-600"
            >
              <Play className="w-4 h-4 mr-1" />
              {t("player.playCurrentPage")}
            </Button>
          </div>
        }
      />
    </div>
  );
}
