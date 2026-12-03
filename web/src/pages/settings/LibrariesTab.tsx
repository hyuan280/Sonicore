import { useState, useRef, useCallback, useEffect } from "react";
import { useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import { Link } from "react-router-dom";
import { ROUTES } from "../../lib/constants";
import { translateApiError } from "../../i18n/errorCodes";
import { useLibrary } from "../../stores/library";
import { useAuth } from "../../stores/auth";
import { useScan } from "../../stores/scan";
import {
  rememberTrackCover,
  saveLocalQueue,
  savePlayerState,
  usePlayer,
  type PlayerTrack,
} from "../../stores/player";
import TrackCoverModal from "./TrackCoverModal";
import { Button } from "../../components/ui/button";
import { Input } from "../../components/ui/input";
import { Card } from "../../components/ui/card";
import { Modal } from "../../components/ui/modal";
import { api, type LyricsSlots, type ManagedLibrary, type UserLyricsInput } from "../../api/client";
import {
  Music,
  ScanSearch,
  ColumnsSettings,
  Trash2,
  Plus,
  FolderOpen,
  Loader2,
  Search,
  X,
  Image,
  Pen,
  RefreshCw,
  Scan,
  TriangleAlert,
  CircleAlert,
  ChevronLeft,
  ChevronRight,
  ChevronDown,
  FileText,
  Funnel,
} from "lucide-react";
import { formatDuration, performerNames } from "../../lib/utils";
import ArtistLink from "../../components/ArtistLink";
import ArtistSelector, { type SelectedArtist } from "../../components/ArtistSelector";
import ExtIDEditor from "../../components/ExtIDEditor";
import DirectoryPicker from "../../components/DirectoryPicker";
import { usePerPage } from "../../hooks/usePerPage";

const missingTrackFilters = [
  "missing_lyrics",
  "missing_cover",
  "missing_artist",
  "missing_album",
] as const;
type TrackFilter = "no_source" | (typeof missingTrackFilters)[number];
type MetadataSource = { name: string; label: string };

export default function LibrariesTab() {
  const { t } = useTranslation();
  const { libraries: memberLibraries, load: reloadLibs } = useLibrary();
  const userId = useAuth((s) => s.user?.id);
  const [libraries, setLibraries] = useState<ManagedLibrary[]>([]);
  const [libraryError, setLibraryError] = useState<unknown>(null);
  const [libraryRevision, setLibraryRevision] = useState(0);
  const [showForm, setShowForm] = useState(false);
  const [name, setName] = useState("");
  const [path, setPath] = useState("");
  const [createError, setCreateError] = useState("");
  const formRef = useRef<HTMLDivElement>(null);
  // Scan progress lives in a global store so polling continues after this tab
  // unmounts (switching pages) and completion can refresh other views.
  const scanning = useScan((s) => s.scans);
  const scanRevision = useScan((s) => s.revision);
  useEffect(() => {
    const controller = new AbortController();
    void api.libraries.listForManagement(controller.signal).then(
      (data) => {
        if (controller.signal.aborted) return;
        setLibraries(data);
        setLibraryError(null);
      },
      (err: unknown) => {
        if (!controller.signal.aborted) setLibraryError(err);
      },
    );
    return () => controller.abort();
  }, [userId, libraryRevision, scanRevision]);
  const scanFailed = useScan((s) => s.failed);
  const startScan = useScan((s) => s.start);
  const recoverScan = useScan((s) => s.recover);
  const forgetScan = useScan((s) => s.forget);
  const statusCheckSeqRef = useRef(0);

  const [dirPickerOpen, setDirPickerOpen] = useState(false);

  const [scanDialogLib, setScanDialogLib] = useState<string | null>(null);
  const [scanOverwrite, setScanOverwrite] = useState(false);
  const [manageLib, setManageLib] = useState<ManagedLibrary | null>(null);
  const [manageTracks, setManageTracks] = useState<ManageTrack[]>([]);
  const [availableSources, setAvailableSources] = useState<MetadataSource[]>([]);
  const [filterSources, setFilterSources] = useState<MetadataSource[]>([]);
  const [managePage, setManagePage] = useState(1);
  const [managePerPage, setManagePerPage] = usePerPage("manage", 20);
  const [manageTotal, setManageTotal] = useState(0);
  const [manageSearch, setManageSearch] = useState("");
  const [appliedSearch, setAppliedSearch] = useState("");
  const [manageRefreshRevision, setManageRefreshRevision] = useState(0);
  const [sourceFilters, setSourceFilters] = useState<string[]>([]);
  const [trackFilters, setTrackFilters] = useState<TrackFilter[]>([]);
  const filterCount = sourceFilters.length + trackFilters.length;
  const managePanelRef = useRef<HTMLDivElement>(null);
  const filterMenuRef = useRef<HTMLDetailsElement>(null);
  const [filterPanelLayout, setFilterPanelLayout] = useState({ above: false, maxHeight: 0 });
  const [manageLoading, setManageLoading] = useState(false);
  const [managePageEditing, setManagePageEditing] = useState(false);
  const [manageEditValue, setManageEditValue] = useState("");
  const [managePerPageOpen, setManagePerPageOpen] = useState(false);
  const [manageError, setManageError] = useState("");
  const [listError, setListError] = useState("");
  const [deleteTarget, setDeleteTarget] = useState<ManagedLibrary | null>(null);
  const [deletingId, setDeletingId] = useState<string | null>(null);
  const [deleteError, setDeleteError] = useState("");
  const [searching, setSearching] = useState("");
  const [searchModal, setSearchModal] = useState<SearchResultData | null>(null);
  const [lyricsTrack, setLyricsTrack] = useState<ManageTrack | null>(null);
  const [coverTrack, setCoverTrack] = useState<ManageTrack | null>(null);
  const loadSeqRef = useRef(0);
  const searchSeqRef = useRef(0);

  const positionFilterPanel = useCallback(() => {
    const menu = filterMenuRef.current;
    const managePanel = managePanelRef.current;
    if (!menu?.open || !managePanel) return;

    const { top, bottom } = menu.getBoundingClientRect();
    const panel = managePanel.getBoundingClientRect();
    const gap = 4;
    const spaceBelow = panel.bottom - bottom - gap * 2;
    const spaceAbove = top - panel.top - gap * 2;
    const above = spaceBelow < 240 && spaceAbove > spaceBelow;
    setFilterPanelLayout({ above, maxHeight: Math.max(0, above ? spaceAbove : spaceBelow) });
  }, []);

  useEffect(() => {
    if (!manageLib) return;

    function closeFilterMenuOnOutsidePress(event: MouseEvent) {
      const menu = filterMenuRef.current;
      if (menu?.open && event.target instanceof Node && !menu.contains(event.target)) {
        menu.open = false;
      }
    }

    document.addEventListener("mousedown", closeFilterMenuOnOutsidePress, true);
    window.addEventListener("resize", positionFilterPanel);
    return () => {
      document.removeEventListener("mousedown", closeFilterMenuOnOutsidePress, true);
      window.removeEventListener("resize", positionFilterPanel);
    };
  }, [manageLib, positionFilterPanel]);

  useEffect(() => {
    if (!manageLib) return;
    let cancelled = false;
    api.metadata
      .sources()
      .then((d) => {
        if (cancelled) return;
        setAvailableSources(d.sources || []);
        setFilterSources(d.filter_sources || d.sources || []);
      })
      .catch((err) => {
        console.error("Failed to load metadata sources:", err);
      });
    return () => {
      cancelled = true;
    };
  }, [manageLib]);

  const timerRef = useRef<ReturnType<typeof setTimeout>>(undefined);

  const manageTotalPages = Math.ceil(manageTotal / managePerPage);
  const manageCommitPage = (val: string) => {
    const v = parseInt(val);
    if (v >= 1 && v <= manageTotalPages) setManagePage(v);
    setManagePageEditing(false);
  };
  const manageStartEdit = () => {
    setManageEditValue("");
    setManagePageEditing(true);
  };

  useEffect(() => {
    if (!manageLib) return;
    // Sequence guard: a slow stale response must not overwrite a newer one
    // when the user flips pages or types in the search box quickly.
    const seq = ++loadSeqRef.current;
    setManageLoading(true);
    setManageError("");
    const params: Record<string, string> = {
      libId: manageLib.id,
      page: String(managePage),
      per_page: String(managePerPage),
      all: "1",
      manage: "1",
    };
    if (appliedSearch) params.q = appliedSearch;
    if (sourceFilters.length) params.sources = sourceFilters.join(",");
    for (const filter of trackFilters) params[filter] = "1";
    api.data
      .tracksQuery(params)
      .then((d) => {
        if (seq !== loadSeqRef.current) return;
        const total = d.total || 0;
        const lastPage = Math.max(1, Math.ceil(total / managePerPage));
        setManageTracks(d.items || []);
        setManageTotal(total);
        if (managePage > lastPage) setManagePage(lastPage);
      })
      .catch((err: unknown) => {
        if (seq !== loadSeqRef.current) return;
        setManageTracks([]);
        setManageTotal(0);
        setManageError(translateApiError(t, err));
      })
      .finally(() => {
        if (seq === loadSeqRef.current) setManageLoading(false);
      });
  }, [
    manageLib,
    managePage,
    managePerPage,
    appliedSearch,
    sourceFilters,
    trackFilters,
    manageRefreshRevision,
    scanRevision,
    t,
  ]);

  useEffect(() => {
    return () => clearTimeout(timerRef.current);
  }, []);

  function applySearch(value: string) {
    clearTimeout(timerRef.current);
    setAppliedSearch(value.trim());
    setManagePage(1);
  }

  const refreshManageTracks = () => setManageRefreshRevision((revision) => revision + 1);

  function submitSearch() {
    if (managePage === 1 && manageSearch.trim() === appliedSearch) refreshManageTracks();
    applySearch(manageSearch);
  }

  function toggleTrackFilter(filter: TrackFilter) {
    setTrackFilters((current) =>
      current.includes(filter) ? current.filter((value) => value !== filter) : [...current, filter],
    );
    applySearch(manageSearch);
  }

  function toggleSourceFilter(source: string) {
    setSourceFilters((current) =>
      current.includes(source) ? current.filter((value) => value !== source) : [...current, source],
    );
    applySearch(manageSearch);
  }

  useEffect(() => {
    if (!showForm) return;
    const el = formRef.current;
    if (!el) return;
    requestAnimationFrame(() => {
      const container = el.closest("main");
      if (container) {
        container.scrollTo({ top: container.scrollHeight, behavior: "smooth" });
      } else {
        el.scrollIntoView({ behavior: "smooth", block: "end" });
      }
    });
  }, [showForm]);

  // On mount / libraries loaded, resume tracking any scan already running
  // (e.g. started before this tab remounted). track() is idempotent, and the
  // polling loop lives in the global store so it survives unmounting this tab.
  // The seq + cancelled guard makes stale responses from a previous pass (or a
  // deleted library) harmless.
  useEffect(() => {
    const libraryIds = new Set(memberLibraries.map((lib) => lib.id));
    for (const lib of libraries) {
      if (lib.can_scan) libraryIds.add(lib.id);
    }
    if (libraryIds.size === 0) return;
    let cancelled = false;
    const seq = ++statusCheckSeqRef.current;
    setListError("");
    Promise.all(
      Array.from(libraryIds, (id) =>
        api.libraries.scanStatus(id).then((status) => {
          if (cancelled || seq !== statusCheckSeqRef.current) return;
          // Reconciling a successful read clears any give-up flag and either
          // resumes progress or refreshes data if the scan ended meanwhile.
          recoverScan(id, status);
        }),
      ),
    ).catch((err) => {
      if (cancelled || seq !== statusCheckSeqRef.current) return;
      setListError(translateApiError(t, err));
    });
    return () => {
      cancelled = true;
      statusCheckSeqRef.current++;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [memberLibraries, libraries, recoverScan]);

  const beginScan = useCallback(
    async (id: string, mode?: string) => {
      setListError("");
      try {
        await startScan(id, mode);
      } catch (err) {
        setListError(translateApiError(t, err));
      }
    },
    [startScan, t],
  );

  const create = async () => {
    setCreateError("");
    try {
      await api.libraries.create({ name, path });
      setName("");
      setPath("");
      setShowForm(false);
      reloadLibs();
      setLibraryRevision((n) => n + 1);
    } catch (err) {
      setCreateError(translateApiError(t, err));
    }
  };

  const performDelete = async (id: string) => {
    setListError("");
    setDeleteError("");
    setDeletingId(id);
    try {
      await api.libraries.delete(id);
    } catch (err) {
      // The backend refuses (409) when a scan is still stopping; show it in the
      // modal (and page) so the user sees why, and keep tracking the library.
      const msg = translateApiError(t, err);
      setDeleteError(msg);
      setListError(msg);
      setDeletingId(null);
      return;
    }
    // Delete succeeded (the backend cancelled any running scan); stop tracking
    // this library so it is never polled again. Close the confirm modal only if
    // it is still showing this library (the user may have dismissed it).
    forgetScan(id);
    setDeletingId(null);
    setDeleteTarget((cur) => (cur && cur.id === id ? null : cur));
    reloadLibs();
    setLibraryRevision((n) => n + 1);
    api.user
      .getQueue()
      .then((data: UserQueue) => {
        if (data?.tracks) {
          usePlayer.setState({
            queue: data.tracks,
            queueIdx: data.queue_idx ?? 0,
            shuffleOrder: data.shuffle_order ?? [],
            shuffleIdx: data.shuffle_idx ?? 0,
            mode: data.mode ?? "normal",
          });
        }
        if (!data?.tracks?.length) {
          usePlayer.setState({ track: null, playing: false });
        }
      })
      .catch(() => {});
  };

  return (
    <div className="space-y-4">
      {listError && <p className="text-sm text-red-400">{listError}</p>}
      {libraryError !== null && libraryError !== undefined && (
        <p className="text-sm text-red-400">{translateApiError(t, libraryError)}</p>
      )}
      {libraries.map((lib) => {
        const prog = scanning[lib.id];
        const ownsLibrary = lib.owner_id === userId;
        const canAccessScan = lib.can_scan;
        return (
          <Card key={lib.id} className="p-4">
            <div className="flex items-center justify-between">
              <div className="flex items-center gap-3 min-w-0">
                <Music className="w-4 h-4 text-green-500 shrink-0" />
                <div className="min-w-0">
                  <p className="text-sm font-medium truncate flex items-center gap-2">
                    {lib.name}
                    {(lib.last_scan_errors || 0) > 0 && (
                      <span
                        className="text-yellow-500 text-xs flex items-center gap-0.5 shrink-0"
                        title={t("settings.scanErrors", { count: lib.last_scan_errors })}
                      >
                        <TriangleAlert className="w-4 h-4" />
                        {lib.last_scan_errors}
                      </span>
                    )}
                    {scanFailed[lib.id] && (
                      <span
                        className="text-red-400 flex items-center shrink-0"
                        title={t("settings.scanStatusFailed")}
                      >
                        <CircleAlert className="w-4 h-4" />
                      </span>
                    )}
                  </p>
                  <p className="text-xs text-zinc-500 truncate">
                    {lib.track_count} tracks{lib.path && ` · ${lib.path}`}
                  </p>
                </div>
              </div>
              <div className="flex items-center gap-2 shrink-0">
                {prog ? (
                  <>
                    {(prog.errors ?? 0) > 0 && (
                      <span className="text-yellow-500 text-xs font-semibold tabular-nums flex items-center gap-0.5">
                        <TriangleAlert className="w-3.5 h-3.5" />
                        {prog.errors}
                      </span>
                    )}
                    <span className="text-sm font-semibold text-zinc-300 tabular-nums">
                      {prog.scanned}/{prog.total || "?"}
                    </span>
                  </>
                ) : null}
                <Button
                  variant="ghost"
                  size="sm"
                  onClick={() => setManageLib(lib)}
                  disabled={!!prog || deletingId === lib.id}
                >
                  <ColumnsSettings className="w-4 h-4" />
                </Button>
                {canAccessScan && (
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={() => {
                      setScanDialogLib(lib.id);
                      setScanOverwrite(false);
                    }}
                    disabled={!!prog || deletingId === lib.id}
                  >
                    {prog ? (
                      <Loader2 className="w-4 h-4 animate-spin" />
                    ) : (
                      <ScanSearch className="w-4 h-4" />
                    )}
                  </Button>
                )}
                {deletingId === lib.id && (
                  <span className="flex items-center gap-1.5 px-1 text-xs text-zinc-400 whitespace-nowrap">
                    <Loader2 className="w-4 h-4 animate-spin" />
                    {t("settings.deleting")}
                  </span>
                )}
                {ownsLibrary && deletingId !== lib.id && (
                  <Button
                    variant="ghost"
                    size="sm"
                    onClick={() => {
                      setDeleteError("");
                      setDeleteTarget(lib);
                    }}
                    disabled={deletingId !== null}
                  >
                    <Trash2 className="w-4 h-4 text-red-400" />
                  </Button>
                )}
              </div>
            </div>
          </Card>
        );
      })}

      {!showForm && (
        <Card
          role="button"
          tabIndex={0}
          aria-label={t("settings.addLibrary")}
          className="group relative p-4 overflow-hidden border-dashed cursor-pointer hover:border-zinc-500 focus:border-green-500 focus:outline-none transition-colors"
          onClick={() => {
            setCreateError("");
            setShowForm(true);
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter" || e.key === " ") {
              e.preventDefault();
              setCreateError("");
              setShowForm(true);
            }
          }}
        >
          <div
            aria-hidden="true"
            className="flex items-center justify-between gap-3 min-w-0 blur-[3px] select-none pointer-events-none"
          >
            <div className="flex items-center gap-3 min-w-0 flex-1">
              <Music className="w-4 h-4 text-green-500 shrink-0" />
              <div className="min-w-0 flex-1">
                <span className="block h-5 w-40 max-w-full rounded bg-zinc-700/80" />
                <span className="block h-4 w-64 max-w-full rounded bg-zinc-700/50" />
              </div>
            </div>
            <div className="flex items-center gap-2 shrink-0">
              <Button variant="ghost" size="sm" tabIndex={-1}>
                <ColumnsSettings className="w-4 h-4" />
              </Button>
              <Button variant="ghost" size="sm" tabIndex={-1}>
                <ScanSearch className="w-4 h-4" />
              </Button>
              <Button variant="ghost" size="sm" tabIndex={-1}>
                <Trash2 className="w-4 h-4 text-red-400" />
              </Button>
            </div>
          </div>
          <div className="absolute inset-0 flex items-center justify-center">
            <span className="w-9 h-9 rounded-full border-2 border-dashed border-zinc-600 bg-zinc-800/90 flex items-center justify-center shadow-lg transition-colors group-hover:border-green-500 group-focus:border-green-500">
              <Plus className="w-4 h-4 text-zinc-300 transition-colors group-hover:text-green-400 group-focus:text-green-400" />
            </span>
          </div>
        </Card>
      )}

      {showForm && (
        <div ref={formRef}>
          <Card className="space-y-3">
            <Input
              placeholder={t("settings.libraryName")}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
            <div>
              <button
                onClick={() => setDirPickerOpen(true)}
                className="w-full flex items-center gap-2 bg-zinc-800 text-sm text-zinc-300 rounded-lg px-3 py-2.5 border border-zinc-700 hover:border-zinc-500 cursor-pointer text-left"
              >
                <FolderOpen className="w-4 h-4 text-yellow-500 shrink-0" />
                <span className="truncate flex-1">{path || t("settings.selectDirectory")}</span>
              </button>
            </div>
            <DirectoryPicker
              open={dirPickerOpen}
              initialPath={path}
              onClose={() => setDirPickerOpen(false)}
              onSelect={setPath}
            />
            {createError && <p className="text-sm text-red-400">{createError}</p>}
            <div className="flex items-center gap-2">
              <Button size="sm" onClick={create}>
                {t("settings.create")}
              </Button>
              <Button
                size="sm"
                className="bg-zinc-600 hover:bg-zinc-500 text-white"
                onClick={() => {
                  setShowForm(false);
                  setName("");
                  setPath("");
                  setCreateError("");
                }}
              >
                {t("settings.cancel")}
              </Button>
            </div>
          </Card>
        </div>
      )}

      {/* Delete confirm dialog */}
      {deleteTarget && (
        <Modal
          title={t("settings.deleteLibrary")}
          onClose={() => setDeleteTarget(null)}
          className="max-w-md"
        >
          <div className="space-y-4">
            <p className="text-sm text-zinc-400 truncate">{deleteTarget.name}</p>
            {deleteError && <p className="text-sm text-red-400">{deleteError}</p>}
            {deletingId === deleteTarget.id ? (
              <div className="flex items-center justify-center gap-2 py-2 text-sm text-zinc-400">
                <Loader2 className="w-4 h-4 animate-spin" />
                {t("settings.deleting")}
              </div>
            ) : (
              <div className="flex justify-end gap-2">
                <Button variant="ghost" onClick={() => setDeleteTarget(null)}>
                  {t("settings.cancel")}
                </Button>
                <Button
                  variant="danger"
                  onClick={() => {
                    void performDelete(deleteTarget.id);
                  }}
                >
                  {t("settings.delete")}
                </Button>
              </div>
            )}
          </div>
        </Modal>
      )}

      {/* Scan dialog */}
      {scanDialogLib && (
        <div
          className="fixed inset-0 z-50 flex items-center justify-center bg-black/60 backdrop-blur-sm"
          onClick={() => setScanDialogLib(null)}
        >
          <div
            className="bg-zinc-900 border border-zinc-700 rounded-xl p-6 w-full max-w-md shadow-xl space-y-4"
            onClick={(e) => e.stopPropagation()}
          >
            <h2 className="text-lg font-bold">{t("settings.scanLibrary")}</h2>
            <label
              className="flex items-center gap-3 p-3 rounded-lg bg-zinc-800 cursor-pointer"
              onClick={() => setScanOverwrite(false)}
            >
              <input
                type="radio"
                checked={!scanOverwrite}
                onChange={() => setScanOverwrite(false)}
                className="accent-green-500"
              />
              <div>
                <p className="text-sm font-medium">{t("settings.searchMissing")}</p>
                <p className="text-xs text-zinc-400">{t("settings.searchMissingDesc")}</p>
              </div>
            </label>
            <label
              className="flex items-center gap-3 p-3 rounded-lg bg-zinc-800 cursor-pointer"
              onClick={() => setScanOverwrite(true)}
            >
              <input
                type="radio"
                checked={scanOverwrite}
                onChange={() => setScanOverwrite(true)}
                className="accent-green-500"
              />
              <div>
                <p className="text-sm font-medium">{t("settings.overwriteAll")}</p>
                <p className="text-xs text-zinc-400">{t("settings.overwriteAllDesc")}</p>
              </div>
            </label>
            <div className="flex justify-end gap-2 pt-2">
              <Button variant="ghost" onClick={() => setScanDialogLib(null)}>
                {t("settings.cancel")}
              </Button>
              <Button
                variant="primary"
                onClick={() => {
                  const id = scanDialogLib;
                  const mode = scanOverwrite ? "overwrite" : "missing";
                  setScanDialogLib(null);
                  beginScan(id, mode);
                }}
              >
                {t("settings.startScan")}
              </Button>
            </div>
          </div>
        </div>
      )}

      {/* Library manage modal (full-screen) */}
      {manageLib && (
        <div
          ref={managePanelRef}
          className="fixed inset-0 bottom-16 z-50 bg-zinc-950 flex flex-col"
        >
          {/* Header */}
          <div className="relative flex items-center px-6 py-4 border-b border-zinc-800 shrink-0">
            <div className="shrink-0">
              <h2 className="text-lg font-bold">{manageLib.name}</h2>
            </div>
            <div className="absolute left-1/2 -translate-x-1/2 w-full max-w-[60%] min-w-[200px] px-6">
              <input
                type="text"
                placeholder={t("search.searchTracks")}
                value={manageSearch}
                onChange={(e) => {
                  const value = e.target.value;
                  setManageSearch(value);
                  clearTimeout(timerRef.current);
                  timerRef.current = setTimeout(() => applySearch(value), 500);
                }}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.nativeEvent.isComposing) submitSearch();
                }}
                className="w-full px-3 py-1.5 pr-8 text-sm bg-zinc-800 text-zinc-300 border-none outline-none placeholder-zinc-500"
              />
              {manageSearch && (
                <button
                  onClick={() => {
                    setManageSearch("");
                    applySearch("");
                  }}
                  className="absolute right-7 top-1/2 -translate-y-1/2 p-1 text-zinc-500 hover:text-white cursor-pointer"
                >
                  <X className="w-4 h-4" />
                </button>
              )}
            </div>
            <div className="flex-1" />
            <button
              onClick={() => {
                loadSeqRef.current++;
                setManageLib(null);
                setLyricsTrack(null);
                setCoverTrack(null);
                setManageTracks([]);
                setManageSearch("");
                applySearch("");
                setSourceFilters([]);
                setTrackFilters([]);
                setManageTotal(0);
                setManageError("");
              }}
              className="p-2 rounded-lg hover:bg-zinc-800 cursor-pointer shrink-0"
            >
              <X className="w-5 h-5" />
            </button>
          </div>
          {/* Keep the toolbar outside the track list's scroll clipping. */}
          <div className="relative z-10 shrink-0 bg-zinc-950 py-2">
            <div className="flex flex-wrap items-center justify-between gap-2 px-6 mb-2">
              <details ref={filterMenuRef} onToggle={positionFilterPanel} className="relative">
                <summary className="flex cursor-pointer list-none items-center gap-2 rounded-lg bg-zinc-800 px-3 py-2 text-sm text-zinc-300 hover:text-white">
                  <Funnel className="h-4 w-4" />
                  {t("settings.trackFilters.title")}
                  {filterCount > 0 && <span className="text-green-400">{filterCount}</span>}
                </summary>
                <div
                  className={`absolute left-0 z-20 grid w-56 gap-3 overflow-y-auto rounded-lg border border-zinc-700 bg-zinc-900 p-3 text-sm shadow-xl ${filterPanelLayout.above ? "bottom-full mb-1" : "top-full mt-1"}`}
                  style={{ maxHeight: filterPanelLayout.maxHeight }}
                >
                  <fieldset className="space-y-1">
                    <legend className="mb-1 text-xs text-zinc-400">
                      {t("settings.trackFilters.sources")}
                    </legend>
                    <label className="flex cursor-pointer items-center gap-2">
                      <input
                        type="checkbox"
                        className="accent-green-500"
                        checked={trackFilters.includes("no_source")}
                        onChange={() => toggleTrackFilter("no_source")}
                      />
                      {t("settings.trackFilters.no_source")}
                    </label>
                    {filterSources.map(({ name, label }) => (
                      <label key={name} className="flex cursor-pointer items-center gap-2">
                        <input
                          type="checkbox"
                          className="accent-green-500"
                          checked={sourceFilters.includes(name)}
                          onChange={() => toggleSourceFilter(name)}
                        />
                        {label}
                      </label>
                    ))}
                  </fieldset>
                  <fieldset className="space-y-1">
                    <legend className="mb-1 text-xs text-zinc-400">
                      {t("settings.trackFilters.missing")}
                    </legend>
                    {missingTrackFilters.map((filter) => (
                      <label key={filter} className="flex cursor-pointer items-center gap-2">
                        <input
                          type="checkbox"
                          className="accent-green-500"
                          checked={trackFilters.includes(filter)}
                          onChange={() => toggleTrackFilter(filter)}
                        />
                        {t(`settings.trackFilters.${filter}`)}
                      </label>
                    ))}
                  </fieldset>
                  <button
                    type="button"
                    disabled={!filterCount}
                    className="w-fit cursor-pointer text-zinc-400 hover:text-white disabled:cursor-default disabled:opacity-50"
                    onClick={() => {
                      setSourceFilters([]);
                      setTrackFilters([]);
                      applySearch(manageSearch);
                    }}
                  >
                    {t("settings.trackFilters.clear")}
                  </button>
                </div>
              </details>
              <div className="ml-auto flex flex-wrap items-center justify-end gap-2">
                <span className="text-sm text-zinc-400">
                  {t("settings.trackCount", { count: manageTotal })}
                </span>
                <div className="flex items-center rounded-lg bg-zinc-800">
                  <div className="relative">
                    <button
                      onClick={() => setManagePerPageOpen(!managePerPageOpen)}
                      className="px-3 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 rounded-l-lg cursor-pointer transition-colors"
                    >
                      {managePerPage} <ChevronDown className="w-4 h-4 inline-block -m-0.5" />
                    </button>
                    {managePerPageOpen && (
                      <div
                        className="absolute top-full left-0 mt-1 bg-zinc-800 rounded-lg shadow-xl z-50 py-1"
                        onClick={() => setManagePerPageOpen(false)}
                      >
                        {[10, 20, 50].map((n) => (
                          <button
                            key={n}
                            onClick={() => {
                              setManagePerPage(n);
                              setManagePage(1);
                              setManagePerPageOpen(false);
                            }}
                            className={`w-full text-left px-3 py-1.5 text-sm cursor-pointer ${managePerPage === n ? "text-white" : "text-zinc-400 hover:text-white"}`}
                          >
                            {n}
                          </button>
                        ))}
                      </div>
                    )}
                  </div>
                  <span className="w-px h-4 bg-zinc-700" />
                  <div className="w-24 flex items-center justify-center relative shrink-0">
                    {managePageEditing && (
                      <>
                        <input
                          type="text"
                          inputMode="numeric"
                          value={manageEditValue}
                          onChange={(e) => setManageEditValue(e.target.value)}
                          onBlur={() => manageCommitPage(manageEditValue)}
                          onKeyDown={(e) => {
                            if (e.key === "Enter") manageCommitPage(manageEditValue);
                          }}
                          autoFocus
                          placeholder={`/ ${manageTotalPages || 1}`}
                          className="w-full text-center py-2 text-sm bg-transparent text-zinc-400 border-none outline-none"
                        />
                        {manageTotalPages > 1 && (
                          <div className="absolute left-0 top-full mt-1 bg-zinc-800 rounded-lg shadow-xl z-50 py-1 max-h-48 overflow-y-auto min-w-[3rem]">
                            {(() => {
                              // Render only ~50 pages around the current one;
                              // the input above stays for arbitrary jumps.
                              const half = 25;
                              const start = Math.max(1, managePage - half);
                              const end = Math.min(manageTotalPages, managePage + half);
                              const pages: number[] = [];
                              for (let n = start; n <= end; n++) pages.push(n);
                              return pages.map((n) => (
                                <button
                                  key={n}
                                  onMouseDown={() => {
                                    setManagePage(n);
                                    setManagePageEditing(false);
                                  }}
                                  className={`w-full text-center px-3 py-1.5 text-sm cursor-pointer ${n === managePage ? "text-white" : "text-zinc-400 hover:text-white"}`}
                                >
                                  {n}
                                </button>
                              ));
                            })()}
                          </div>
                        )}
                      </>
                    )}
                    {!managePageEditing && manageTotalPages > 1 && (
                      <button
                        type="button"
                        onClick={manageStartEdit}
                        className="text-sm text-zinc-400 cursor-pointer hover:text-white hover:bg-zinc-700 w-full text-center py-2 transition-colors"
                      >
                        {managePage} / {manageTotalPages}
                      </button>
                    )}
                    {!managePageEditing && manageTotalPages <= 1 && (
                      <span className="text-sm text-zinc-400 w-full text-center py-2">1 / 1</span>
                    )}
                  </div>
                  <span className="w-px h-4 bg-zinc-700" />
                  <button
                    disabled={managePage <= 1}
                    onClick={() => setManagePage((p) => p - 1)}
                    className="flex items-center justify-center gap-1 px-2 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 disabled:opacity-30 disabled:hover:bg-transparent cursor-pointer transition-colors min-w-[3.5rem]"
                  >
                    <ChevronLeft className="w-4 h-4" />
                    {t("trackTable.prev")}
                  </button>
                  <span className="w-px h-4 bg-zinc-700" />
                  <button
                    disabled={managePage >= manageTotalPages}
                    onClick={() => setManagePage((p) => p + 1)}
                    className="flex items-center justify-center gap-1 px-2 py-2 text-sm text-zinc-400 hover:text-white hover:bg-zinc-700 rounded-r-lg disabled:opacity-30 disabled:hover:bg-transparent cursor-pointer transition-colors min-w-[3.5rem]"
                  >
                    {t("trackTable.next")}
                    <ChevronRight className="w-4 h-4" />
                  </button>
                </div>
              </div>
            </div>
            <div className="flex items-center gap-1 text-xs text-zinc-500 px-6 py-1">
              <span className="flex-1 min-w-0">{t("trackTable.title")}</span>
              <span className="w-24 shrink-0 text-center">{t("trackTable.version")}</span>
              <span className="w-32 shrink-0 text-center hidden sm:block">
                {t("trackTable.artist")}
              </span>
              <span className="w-32 shrink-0 text-center hidden sm:block">
                {t("trackTable.album")}
              </span>
              <span className="w-16 shrink-0 text-center">{t("trackTable.format")}</span>
              <span className="w-16 shrink-0 text-center">{t("trackTable.duration")}</span>
              <span className="w-36 shrink-0 text-center">{t("trackTable.actions")}</span>
            </div>
          </div>
          <div className="min-h-0 flex-1 overflow-y-auto pb-6">
            {manageError && (
              <p className="text-sm text-red-400 px-6 py-2 text-center">{manageError}</p>
            )}
            {manageLoading ? (
              <div className="flex items-center justify-center h-[50vh] text-zinc-500">
                <Loader2 className="w-5 h-5 animate-spin mr-2" /> {t("settings.loadingTracks")}
              </div>
            ) : manageTracks.length === 0 ? (
              <div className="flex items-center justify-center h-[50vh] text-zinc-500">
                {t("trackTable.noResults")}
              </div>
            ) : (
              <div className="space-y-1 px-6">
                {manageTracks.map((trk: ManageTrack) => (
                  <div
                    key={trk.id}
                    className="flex items-center gap-1 py-1 rounded-lg hover:bg-zinc-800/50 text-sm group"
                  >
                    <span className="flex-1 min-w-0 truncate">{trk.title}</span>
                    <span
                      className={`w-24 shrink-0 text-center truncate text-xs ${(trk.version ?? 0) >= 1 ? "text-blue-400" : "text-zinc-600"}`}
                    >
                      {trk.version_label || (trk.version ? `V${trk.version}` : "")}
                    </span>
                    <span className="w-32 shrink-0 truncate text-center text-zinc-400 hidden sm:block">
                      <ArtistLink artists={trk.artists} />
                    </span>
                    <span className="w-32 shrink-0 truncate text-center text-zinc-500 hidden sm:block">
                      {trk.albums?.[0]?.id ? (
                        <Link
                          to={`${ROUTES.albums}/${trk.albums[0].id}`}
                          className="hover:text-white transition-colors"
                          onClick={(e) => e.stopPropagation()}
                        >
                          {trk.albums[0].title || ""}
                        </Link>
                      ) : (
                        <span>{trk.albums?.[0]?.title || ""}</span>
                      )}
                    </span>
                    <span className="w-16 shrink-0 text-center text-zinc-500">
                      {trk.suffix || trk.file_format || ""}
                    </span>
                    <span className="w-16 shrink-0 text-center text-zinc-400">
                      {formatDuration(trk.duration)}
                    </span>
                    <span className="w-36 shrink-0 flex items-center justify-center gap-1 pointer-fine:opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 transition-opacity">
                      <button
                        onClick={async () => {
                          // Sequence guard: closing the modal or scanning
                          // another track invalidates any in-flight response.
                          const seq = ++searchSeqRef.current;
                          setSearching(trk.id);
                          setSearchModal({ sessionID: seq, track: trk, edit: {} });
                          try {
                            const result = await api.metadata.searchTrack({ track_id: trk.id });
                            if (seq !== searchSeqRef.current) return;
                            setSearchModal({ sessionID: seq, track: trk, result, edit: {} });
                          } catch (err) {
                            if (seq !== searchSeqRef.current) return;
                            setSearchModal({
                              sessionID: seq,
                              track: trk,
                              error: apiErrorText(t, err),
                            });
                          }
                          if (seq === searchSeqRef.current) setSearching("");
                        }}
                        className="p-1 rounded text-zinc-500 hover:text-green-400 cursor-pointer"
                        title={t("metadata.viewMetadata")}
                      >
                        {searching === trk.id ? (
                          <Loader2 className="w-4 h-4 animate-spin" />
                        ) : (
                          <Scan className="w-4 h-4" />
                        )}
                      </button>
                      <button
                        type="button"
                        onClick={() => setLyricsTrack(trk)}
                        className="p-1 rounded text-zinc-500 hover:text-blue-400 cursor-pointer"
                        title={t("metadata.editLyrics")}
                        aria-label={t("metadata.editLyrics")}
                      >
                        <FileText className="w-4 h-4" />
                      </button>
                      <button
                        type="button"
                        onClick={() => setCoverTrack(trk)}
                        className="p-1 rounded text-zinc-500 hover:text-yellow-400 cursor-pointer"
                        title={t("metadata.changeCoverArt")}
                        aria-label={t("metadata.changeCoverArt")}
                      >
                        <Image className="w-4 h-4" />
                      </button>
                    </span>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      )}
      {manageLib && lyricsTrack && (
        <LyricsModal
          key={lyricsTrack.id}
          track={lyricsTrack}
          onClose={() => setLyricsTrack(null)}
          onSaved={refreshManageTracks}
        />
      )}
      {manageLib && coverTrack && (
        <TrackCoverModal
          key={coverTrack.id}
          track={coverTrack}
          onClose={() => setCoverTrack(null)}
          onSaved={(imageId) => {
            const id = coverTrack.id;
            const coverRevision = Date.now();
            rememberTrackCover(id, imageId, coverRevision);
            usePlayer.setState(({ track, queue }) => ({
              track:
                track?.id === id ? { ...track, cover_image_id: imageId, coverRevision } : track,
              queue: queue.map((item) =>
                item.id === id ? { ...item, cover_image_id: imageId, coverRevision } : item,
              ),
            }));
            if (usePlayer.getState().track?.id === id) savePlayerState();
            saveLocalQueue();
            refreshManageTracks();
          }}
        />
      )}
      {searchModal && (
        <SearchResultModal
          key={searchModal.sessionID}
          data={searchModal}
          onClose={() => {
            if (searchModal.sessionID !== searchSeqRef.current) return;
            // Invalidate any in-flight metadata search so a late response
            // cannot re-open the just-closed modal.
            searchSeqRef.current++;
            // Reset the row spinner too — the seq guard above would
            // otherwise skip its reset and leave it spinning forever.
            setSearching("");
            setSearchModal(null);
          }}
          onUpdate={(edit) =>
            setSearchModal((prev) =>
              prev?.sessionID === searchModal.sessionID ? { ...prev, edit } : prev,
            )
          }
          onSaved={() => {
            if (searchModal.sessionID !== searchSeqRef.current) return;
            refreshManageTracks();
          }}
          availableSources={availableSources}
        />
      )}
    </div>
  );
}

interface TrackArtist {
  artist_id: string;
  name?: string;
  role?: string;
  artist?: { name?: string };
}

interface ManageTrack {
  id: string;
  title: string;
  version?: number;
  version_label?: string;
  suffix?: string;
  file_format?: string;
  duration: number;
  cover_image_id?: string;
  artists?: TrackArtist[];
  albums?: Array<{ id?: string; title?: string }>;
}

interface TrackEdit {
  title?: string;
  year?: string | number;
  genre?: string;
  version_label?: string;
}

interface AlbumSearchResult {
  title?: string;
  external_id?: string;
  artist?: string;
  source?: string;
}

interface UserQueue {
  tracks?: PlayerTrack[];
  queue_idx?: number;
  shuffle_order?: number[];
  shuffle_idx?: number;
  mode?: "normal" | "all" | "one" | "shuffle";
}

interface SearchResultData {
  sessionID: number;
  track?: ManageTrack & {
    external_id?: string;
    file_name?: string;
    file_hash?: string;
    album?: string;
    metadata_source?: string;
    year?: number;
    genre?: string;
  };
  result?: {
    matched?: boolean;
    cached?: boolean;
    track_external_id?: string;
    source?: string;
    title?: string;
    album?: string;
    album_external_id?: string;
    year?: number;
    genre?: string;
    file_hash?: string;
    artists?: Array<{ name?: string; external_id?: string; source?: string }>;
    albums?: Array<{ id?: string; title?: string; external_id?: string; source?: string }>;
  };
  edit?: TrackEdit;
  error?: string;
}

// Translates API errors (objects carrying a status, as thrown by the api
// client) and falls back to the network-error message for anything else
// (e.g. fetch TypeErrors without structured error data).
function apiErrorText(t: TFunction, err: unknown): string {
  const e = err as { status?: unknown };
  if (e && typeof e === "object" && typeof e.status === "number") {
    return translateApiError(t, err);
  }
  return t("settings.networkError");
}

// The server limits UTF-8 lyrics content to 256 KiB after stripping a BOM.
const MAX_LYRICS_BYTES = 256 * 1024;
const UTF8_BOM_BYTES = 3;
const LYRICS_FILE_FORMATS = ["lrc", "txt"] as const;
const LYRICS_FILE_ACCEPT = LYRICS_FILE_FORMATS.map((format) => `.${format}`).join(",");

function LyricsModal({
  track,
  onClose,
  onSaved,
}: {
  track: ManageTrack;
  onClose: () => void;
  onSaved: () => void;
}) {
  const { t } = useTranslation();
  const [slots, setSlots] = useState<LyricsSlots | null>(null);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [loadError, setLoadError] = useState<{ cause: unknown } | null>(null);
  const [saved, setSaved] = useState(false);
  const [refreshFailed, setRefreshFailed] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const refreshAttempt = useRef(0);
  const [revision, setRevision] = useState(0);
  const lyricsFileInput = useRef<HTMLInputElement>(null);

  useEffect(() => {
    const controller = new AbortController();
    api.data
      .lyricsSlots(track.id, controller.signal)
      .then((data) => {
        if (controller.signal.aborted) return;
        setSlots(data);
        setLoadError(null);
      })
      .catch((err) => {
        if (!controller.signal.aborted) setLoadError({ cause: err });
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [track.id, revision]);

  function reload() {
    setSlots(null);
    setLoadError(null);
    setLoading(true);
    setRevision((n) => n + 1);
  }

  async function refreshPlayer() {
    const attempt = ++refreshAttempt.current;
    const player = usePlayer.getState();
    if (player.track?.id !== track.id) {
      setRefreshFailed(false);
      setRefreshing(false);
      return;
    }
    setRefreshing(true);
    const result = await player.fetchLyrics(track.id, "refresh");
    if (attempt !== refreshAttempt.current) return;
    setRefreshing(false);
    setRefreshFailed(result === "failed");
  }

  async function save(input: UserLyricsInput | File) {
    setSaving(true);
    setError("");
    setSaved(false);
    setRefreshFailed(false);
    try {
      let payload: UserLyricsInput;
      if (input instanceof File) {
        const format = LYRICS_FILE_FORMATS.find((ext) =>
          input.name.toLowerCase().endsWith(`.${ext}`),
        );
        if (!format || input.size > MAX_LYRICS_BYTES + UTF8_BOM_BYTES) {
          setError(t("metadata.lyrics.uploadHint"));
          return;
        }
        try {
          const lyrics = new TextDecoder("utf-8", { fatal: true }).decode(
            await input.arrayBuffer(),
          );
          if (new TextEncoder().encode(lyrics).byteLength > MAX_LYRICS_BYTES) {
            setError(t("metadata.lyrics.uploadHint"));
            return;
          }
          payload = { lyrics, format };
        } catch {
          setError(t("metadata.lyrics.uploadHint"));
          return;
        }
      } else {
        payload = input;
      }
      await api.data.saveUserLyrics(track.id, payload);
      setSaved(true);
      onSaved();
      reload();
      void refreshPlayer();
    } catch (err) {
      setError(apiErrorText(t, err));
    } finally {
      setSaving(false);
    }
  }

  return (
    <Modal title={t("metadata.editLyrics")} onClose={() => !saving && onClose()}>
      <p className="mb-3 break-words text-sm text-zinc-400">{track.title}</p>
      {error && (
        <p role="alert" className="mb-3 text-sm text-red-400">
          {error}
        </p>
      )}
      {loadError && (
        <p role="alert" className="mb-3 text-sm text-red-400">
          {apiErrorText(t, loadError.cause)}
        </p>
      )}
      {saved && (
        <p role="status" className="mb-3 text-sm text-green-400">
          {t("metadata.lyrics.saved")}
        </p>
      )}
      {refreshFailed && (
        <div role="alert" className="mb-3 flex items-center gap-2 text-sm text-yellow-400">
          {t("metadata.lyrics.refreshFailed")}
          <Button
            size="sm"
            variant="ghost"
            disabled={refreshing}
            onClick={() => void refreshPlayer()}
          >
            {t("metadata.lyrics.retry")}
          </Button>
        </div>
      )}
      {slots?.can_write && slots.active_source === "user" && (
        <p className="mb-3 text-xs text-zinc-400">{t("metadata.lyrics.replaceHint")}</p>
      )}
      {loading && (
        <p role="status" className="text-sm text-zinc-400">
          {t("common.loading")}
        </p>
      )}
      {!loading && slots && (
        <ul className="space-y-2">
          {slots.slots.map(({ source, lyrics, format, error: slotError }) => (
            <li key={source} className="rounded-lg border border-zinc-800 p-3">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex items-center gap-2 text-sm">
                  <span>{t(`metadata.lyrics.sources.${source}`)}</span>
                  <span className="text-zinc-400">
                    {!slotError && (lyrics ? format.toUpperCase() : t("metadata.lyrics.empty"))}
                    {slotError === "invalid_content" && t("metadata.lyrics.slotInvalid")}
                    {slotError === "read_failed" && t("metadata.lyrics.slotReadFailed")}
                  </span>
                  {slots.active_source === source && (
                    <span className="text-green-400">{t("metadata.lyrics.active")}</span>
                  )}
                </div>
                {source !== "user" && slots.can_write && lyrics && !slotError && (
                  <Button
                    type="button"
                    size="sm"
                    variant="ghost"
                    title={t("metadata.lyrics.useHint")}
                    disabled={saving}
                    onClick={() => void save({ source })}
                  >
                    {t("metadata.lyrics.use")}
                  </Button>
                )}
                {source === "user" && slots.can_write && (
                  <>
                    <Button
                      type="button"
                      size="sm"
                      variant="ghost"
                      disabled={saving}
                      onClick={() => lyricsFileInput.current?.click()}
                    >
                      {t("metadata.lyrics.upload")}
                    </Button>
                    <input
                      ref={lyricsFileInput}
                      type="file"
                      accept={LYRICS_FILE_ACCEPT}
                      hidden
                      disabled={saving}
                      onChange={(e) => {
                        const file = e.currentTarget.files?.[0];
                        e.currentTarget.value = "";
                        if (file) void save(file);
                      }}
                    />
                  </>
                )}
              </div>
              {lyrics && (
                <details className="mt-2 text-xs text-zinc-400">
                  <summary className="cursor-pointer">{t("metadata.lyrics.preview")}</summary>
                  <pre
                    tabIndex={0}
                    className="mt-2 max-h-36 overflow-auto whitespace-pre-wrap break-words"
                  >
                    {lyrics}
                  </pre>
                </details>
              )}
            </li>
          ))}
        </ul>
      )}
      {!loading && !slots && (
        <Button size="sm" variant="ghost" onClick={reload}>
          {t("metadata.lyrics.retry")}
        </Button>
      )}
    </Modal>
  );
}

function SearchResultModal({
  data,
  onClose,
  onUpdate,
  onSaved,
  availableSources,
}: {
  data: SearchResultData;
  onClose: () => void;
  onUpdate: (e: TrackEdit) => void;
  onSaved?: () => void;
  availableSources: { name: string; label: string }[];
}) {
  const { t: tModal } = useTranslation();
  const [saving, setSaving] = useState(false);
  const [saveError, setSaveError] = useState("");
  const [selectedArtists, setSelectedArtists] = useState<SelectedArtist[]>([]);
  const [extIDValue, setExtIDValue] = useState("");
  const [extIDEditing, setExtIDEditing] = useState(false);
  const [extIDSearching, setExtIDSearching] = useState(false);
  const [extIDError, setExtIDError] = useState(false);
  const [extIDSource, setExtIDSource] = useState("");
  const [confirmedIdentity, setConfirmedIdentity] = useState({ id: "", source: "", year: 0 });
  const [forceUnmatched, setForceUnmatched] = useState(false);
  const [reidentifying, setReidentifying] = useState(false);
  const [selectedAlbums, setSelectedAlbums] = useState<
    { id?: string; title: string; external_id?: string; artist?: string; source?: string }[]
  >([]);
  const [albumQuery, setAlbumQuery] = useState("");
  const [albumResults, setAlbumResults] = useState<AlbumSearchResult[]>([]);
  const [albumSearching, setAlbumSearching] = useState(false);
  // If the confirmed provider is disabled later, the existing identity can
  // still be kept as-is. Editing the external ID intentionally requires a
  // successful lookup with an enabled provider; the fallback in the dropdown
  // does not restore or replace the confirmed source by itself.
  const lookupSource = availableSources.some((source) => source.name === extIDSource)
    ? extIDSource
    : (availableSources[0]?.name ?? "");
  const clearExtIDError = () => {
    setExtIDError(false);
    setSaveError("");
  };

  useEffect(() => {
    const result = data?.result;
    if (!result?.artists?.length) return;
    setSelectedArtists(
      result.artists.map((a) => ({
        name: a.name || "",
        external_id: a.external_id || "",
        source: a.source,
      })),
    );
  }, [data?.result?.artists]);

  useEffect(() => {
    const extID = data?.result?.track_external_id ?? data?.track?.external_id ?? "";
    setExtIDValue(extID);
    const src = data?.result?.source ?? data?.track?.metadata_source ?? "";
    setExtIDSource(src);
    setConfirmedIdentity({
      id: extID,
      source: src,
      year: data.result?.year || data.track?.year || 0,
    });
    setExtIDError(false);
    setForceUnmatched(false);
    setSaveError("");
  }, [
    data?.result?.track_external_id,
    data?.track?.external_id,
    data?.result?.source,
    data?.track?.metadata_source,
    data?.result?.year,
    data?.track?.year,
  ]);

  useEffect(() => {
    const albums = data?.result?.albums;
    if (albums && albums.length > 0) {
      setSelectedAlbums(
        albums.map((a) => ({
          id: a.id,
          title: a.title || "",
          external_id: a.external_id || "",
          source: a.source,
        })),
      );
    } else if (data?.result?.album) {
      setSelectedAlbums([
        {
          title: data.result.album,
          external_id: data.result.album_external_id || "",
          source: data.result.source,
        },
      ]);
    }
  }, [data?.result?.album, data?.result?.album_external_id, data?.result?.albums]);

  const handleExtIDSearch = async () => {
    const id = extIDValue.trim();
    if (!id || !lookupSource || extIDSearching) return;
    setExtIDSearching(true);
    setExtIDError(false);
    setSaveError("");
    try {
      const result = await api.metadata.searchTrack({
        track_id: data.track?.id || "",
        external_id: id,
        source: lookupSource,
      });
      if (result.matched && result.track_external_id) {
        const source = result.source || lookupSource;
        const identityChanged =
          source !== confirmedIdentity.source || result.track_external_id !== confirmedIdentity.id;
        setExtIDValue(result.track_external_id);
        setExtIDSource(source);
        // Revalidating the same identity must leave existing links and edits intact.
        if (!identityChanged) return;
        setConfirmedIdentity({ id: result.track_external_id, source, year: result.year || 0 });
        onUpdate({
          ...(data.edit ?? {}),
          title: result.title ?? "",
          year: result.year ?? 0,
          genre: result.genre ?? "",
        });
        if (isMatched) {
          setForceUnmatched(true);
        }
        setSelectedAlbums(
          result.album || result.album_external_id
            ? [
                {
                  title: result.album || "",
                  external_id: result.album_external_id || "",
                  artist: result.artists?.[0]?.name || "",
                  source,
                },
              ]
            : [],
        );
        setSelectedArtists(
          (result.artists ?? []).map(
            (a: { name?: string; external_id?: string; source?: string }) => ({
              name: a.name || "",
              external_id: a.external_id || "",
              source: a.source,
            }),
          ),
        );
      } else {
        setExtIDError(true);
        setSaveError(tModal("metadata.externalIdNotFound"));
      }
    } catch (err) {
      setExtIDError(true);
      setSaveError(apiErrorText(tModal, err));
    } finally {
      setExtIDSearching(false);
    }
  };

  const albumSearchSeqRef = useRef(0);

  const doAlbumSearch = async () => {
    if (!albumQuery.trim()) return;
    const seq = ++albumSearchSeqRef.current;
    setAlbumSearching(true);
    try {
      const d = await api.metadata.searchAlbum({
        name: albumQuery.trim(),
        source: extIDSource,
      });
      if (seq !== albumSearchSeqRef.current) return;
      setAlbumResults(d.releases || []);
    } catch {
      if (seq === albumSearchSeqRef.current) setAlbumResults([]);
    }
    if (seq === albumSearchSeqRef.current) setAlbumSearching(false);
  };

  const addAlbum = (al: {
    title: string;
    external_id: string;
    artist?: string;
    source?: string;
  }) => {
    // Selecting an album invalidates any in-flight search so a late
    // response cannot repopulate the results list.
    albumSearchSeqRef.current++;
    const exists = al.external_id
      ? selectedAlbums.some((a) => a.external_id === al.external_id)
      : selectedAlbums.some((a) => a.title === al.title && !a.external_id);
    if (!exists) {
      setSelectedAlbums([...selectedAlbums, al]);
    }
    setAlbumQuery("");
    setAlbumResults([]);
  };

  const removeAlbum = (idx: number) => {
    setSelectedAlbums(selectedAlbums.filter((_, i) => i !== idx));
  };

  const display = data.result;
  const isMatched = display?.matched && display?.track_external_id;
  const locked = !!data?.result?.track_external_id;
  const keepMatchedMetadata = isMatched && !forceUnmatched;
  const artistsToSave: NonNullable<NonNullable<SearchResultData["result"]>["artists"]> =
    keepMatchedMetadata ? (display.artists ?? []) : selectedArtists;
  const missingArtist = !artistsToSave.some((artist) => artist.name?.trim());
  const albumsToSave = selectedAlbums.filter((album) => album.title.trim());
  const primaryAlbum = albumsToSave[0];
  const missingAlbum = !primaryAlbum;
  // Saving a blank year cannot clear it on the server; keep the existing value.
  const editedYear = Number(data.edit?.year);
  const yearToSave =
    Number.isSafeInteger(editedYear) && editedYear > 0 ? editedYear : confirmedIdentity.year;

  useEffect(() => {
    if (data?.result && !(data.result?.matched && data.result?.track_external_id)) {
      setExtIDEditing(true);
    }
  }, [data?.result?.matched, data?.result?.track_external_id]);

  return (
    <div
      className="fixed inset-0 z-50 bg-black/60 flex items-center justify-center"
      onClick={onClose}
    >
      <div
        className="bg-zinc-900 border border-zinc-800 rounded-xl p-6 w-full max-w-xl"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between mb-4">
          <h3 className="font-bold">{tModal("metadata.songMetadata")}</h3>
          <button onClick={onClose} className="p-1 rounded hover:bg-zinc-800 cursor-pointer">
            <X className="w-4 h-4" />
          </button>
        </div>
        <div className="flex items-center gap-2 mb-4">
          <p className="text-xs text-zinc-500 truncate flex-1">{data.track?.title}</p>
          {data.result !== null && data.result !== undefined && data.track?.id && (
            <button
              onClick={async () => {
                setReidentifying(true);
                try {
                  await api.metadata.reidentify({
                    track_id: data.track?.id,
                    file_hash: data.result?.file_hash || data.track?.file_hash || "",
                  });
                  onSaved?.();
                  onClose();
                } catch (err) {
                  console.error("Reidentify failed:", err);
                  setSaveError(apiErrorText(tModal, err));
                  setReidentifying(false);
                  return;
                }
                setReidentifying(false);
              }}
              disabled={reidentifying || extIDSearching || saving}
              className="flex items-center gap-1 px-2 py-0.5 rounded text-xs text-zinc-400 hover:text-zinc-200 hover:bg-zinc-800 cursor-pointer disabled:opacity-50 shrink-0"
            >
              {reidentifying ? (
                <Loader2 className="w-3 h-3 animate-spin" />
              ) : (
                <RefreshCw className="w-3 h-3" />
              )}
              {tModal("metadata.restoreDefaults")}
            </button>
          )}
        </div>
        {data.result === null || data.result === undefined ? (
          <div className="space-y-3">
            <div className="w-full h-1 bg-zinc-700 rounded-full overflow-hidden">
              <div className="h-full bg-green-500 animate-pulse rounded-full w-full" />
            </div>
            <p className="text-sm text-zinc-400 text-center">
              {tModal("settings.loadingMetadata")}
            </p>
          </div>
        ) : data.error ? (
          <p className="text-sm text-red-400">{data.error}</p>
        ) : keepMatchedMetadata ? (
          <div className="space-y-2 text-sm">
            <div className="flex items-center gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right">
                {tModal("metadata.file")}
              </span>
              <span className="text-sm text-zinc-600 truncate flex-1 min-w-0">
                {data.track?.file_name || ""}
              </span>
            </div>
            <div className="flex items-center gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right">
                {tModal("metadata.title")}
              </span>
              <span className="text-sm text-zinc-200 flex-1 min-w-0">{display.title || ""}</span>
            </div>
            <div className="flex items-center gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right">
                {tModal("metadata.artists")}
              </span>
              <span className="text-sm text-zinc-200 flex-1 min-w-0">
                {performerNames(
                  display.artists?.map((a) => ({
                    artist_id: "",
                    name: a.name,
                    role: "performer",
                  })),
                )}
              </span>
            </div>
            <div className="flex items-start gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right mt-1">
                {tModal("metadata.albums")}
              </span>
              <div className="flex-1 min-w-0 bg-zinc-800 rounded-lg p-1.5 space-y-1">
                {selectedAlbums.map((a, i) => (
                  <div key={i} className="flex items-center gap-1 text-sm w-full">
                    <span className="text-zinc-200 truncate flex-1 min-w-0">{a.title}</span>
                    {a.external_id && (
                      <span className="text-xs text-zinc-500 font-mono shrink-0">
                        {a.external_id.substring(0, 8)}
                      </span>
                    )}
                    {(!locked || i > 0) && (
                      <button
                        onClick={() => removeAlbum(i)}
                        className="p-0.5 text-zinc-500 hover:text-red-400 cursor-pointer shrink-0"
                      >
                        <X className="w-3 h-3" />
                      </button>
                    )}
                    {locked && i === 0 && (
                      <span className="text-xs text-green-500 shrink-0">
                        {tModal("metadata.primary")}
                      </span>
                    )}
                  </div>
                ))}
                <div className="border-t border-zinc-700 pt-1">
                  <div className="flex gap-1">
                    <input
                      value={albumQuery}
                      onChange={(e) => setAlbumQuery(e.target.value)}
                      onKeyDown={(e) => {
                        if (e.key === "Enter") doAlbumSearch();
                      }}
                      placeholder={tModal("metadata.searchAlbum")}
                      className="bg-zinc-800 rounded px-2 py-1 text-sm flex-1 min-w-0 focus:outline-none focus:ring-1 focus:ring-green-500"
                    />
                    <button
                      onClick={doAlbumSearch}
                      disabled={albumSearching}
                      className="p-1 text-zinc-400 hover:text-white cursor-pointer"
                    >
                      {albumSearching ? (
                        <Loader2 className="w-3.5 h-3.5 animate-spin" />
                      ) : (
                        <Search className="w-3.5 h-3.5" />
                      )}
                    </button>
                  </div>
                  {albumResults.length > 0 && (
                    <div className="mt-1 border border-zinc-700 rounded-lg max-h-32 overflow-y-auto">
                      {albumResults.map((r, i) => {
                        const added = r.external_id
                          ? selectedAlbums.some((a) => a.external_id === r.external_id)
                          : selectedAlbums.some((a) => a.title === r.title && !a.external_id);
                        return (
                          <button
                            key={i}
                            onClick={() => {
                              addAlbum({
                                title: r.title || "",
                                external_id: r.external_id || "",
                                artist: r.artist || "",
                                source: r.source,
                              });
                            }}
                            className="w-full flex items-center gap-1 px-2 py-1 text-left text-sm hover:bg-zinc-700 cursor-pointer"
                          >
                            <span className="text-zinc-200 truncate min-w-0">{r.title}</span>
                            {!r.external_id && <X className="w-3.5 h-3.5 text-zinc-500 shrink-0" />}
                            {r.artist && (
                              <span className="text-xs text-zinc-500 shrink-0">({r.artist})</span>
                            )}
                            {r.external_id ? (
                              <span className="text-xs text-zinc-500 font-mono shrink-0 ml-auto">
                                {r.external_id.substring(0, 8)}
                              </span>
                            ) : (
                              <span className="text-xs text-green-400 shrink-0 ml-auto">
                                {tModal("metadata.clickToSelect")}
                              </span>
                            )}
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>
              </div>
            </div>
            {(["year", "genre"] as const).map((f) => (
              <div key={f} className="flex items-center gap-2">
                <span className="text-zinc-400 w-20 shrink-0 text-right">
                  {tModal(f === "year" ? "metadata.year" : "metadata.genre")}
                </span>
                <input
                  value={data.edit?.[f] ?? (display[f] || "")}
                  onChange={(e) => onUpdate({ ...(data.edit ?? {}), [f]: e.target.value })}
                  className="bg-zinc-800 rounded px-2 py-0.5 text-sm flex-1 min-w-0 focus:outline-none focus:ring-1 focus:ring-green-500"
                />
              </div>
            ))}
            <div className="flex items-center gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right">
                {tModal("metadata.label")}
              </span>
              <input
                value={data.edit?.version_label ?? data.track?.version_label ?? ""}
                onChange={(e) => onUpdate({ ...(data.edit ?? {}), version_label: e.target.value })}
                className="bg-zinc-800 rounded px-2 py-0.5 text-sm flex-1 min-w-0 focus:outline-none focus:ring-1 focus:ring-green-500"
                placeholder="e.g. FLAC 900kbps"
              />
            </div>
            {availableSources.length > 0 && (
              /* Hide ExternalID row when no sources are available — without a
               source selector the user cannot search, and changing external_id
               requires a confirmed search first */
              <div className="flex items-center gap-2">
                <span className="text-zinc-400 w-20 shrink-0 text-right">
                  {tModal("metadata.externalId")}
                </span>
                {extIDValue && !extIDEditing && !extIDError ? (
                  <div className="flex items-center gap-2 flex-1 min-w-0">
                    <span className="text-sm font-mono text-zinc-400 shrink-0">
                      {extIDSource || "musicbrainz"}
                    </span>
                    <span className="text-zinc-600 shrink-0">|</span>
                    <span className="text-xs font-mono text-zinc-500 flex-1 min-w-0 truncate">
                      {extIDValue}
                    </span>
                    <button
                      onClick={() => setExtIDEditing(true)}
                      className="p-1 rounded hover:bg-zinc-700 cursor-pointer shrink-0"
                    >
                      <Pen className="w-3.5 h-3.5" />
                    </button>
                  </div>
                ) : (
                  <ExtIDEditor
                    extIDValue={extIDValue}
                    setExtIDValue={setExtIDValue}
                    extIDSource={lookupSource}
                    setExtIDSource={setExtIDSource}
                    extIDError={extIDError}
                    clearExtIDError={clearExtIDError}
                    extIDSearching={extIDSearching}
                    disabled={reidentifying || saving}
                    handleExtIDSearch={handleExtIDSearch}
                    availableSources={availableSources}
                    orig={data?.result?.track_external_id ?? data?.track?.external_id ?? ""}
                    placeholder={tModal("metadata.externalIdPlaceholder")}
                  />
                )}
              </div>
            )}
          </div>
        ) : (
          <div className="space-y-2 text-sm">
            <div className="flex items-center gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right">
                {tModal("metadata.file")}
              </span>
              <span className="text-sm text-zinc-600 truncate flex-1 min-w-0">
                {data.track?.file_name || ""}
              </span>
            </div>
            <div className="flex items-center gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right">
                {tModal("metadata.title")}
              </span>
              <input
                value={data.edit?.title ?? data.result?.title ?? (data.track?.title || "")}
                onChange={(e) => onUpdate({ ...(data.edit ?? {}), title: e.target.value })}
                className="bg-zinc-800 rounded px-2 py-0.5 text-sm flex-1 min-w-0 focus:outline-none focus:ring-1 focus:ring-green-500"
              />
            </div>
            <div className="flex items-center gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right text-sm">
                {tModal("metadata.artists")}
              </span>
              <ArtistSelector
                artists={selectedArtists}
                onChange={setSelectedArtists}
                showAdd
                source={extIDSource}
              />
            </div>
            <div className="flex items-start gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right mt-1">
                {tModal("metadata.albums")}
              </span>
              <div className="flex-1 min-w-0 bg-zinc-800 rounded-lg p-1.5 space-y-1">
                {selectedAlbums.map((a, i) => (
                  <div key={i} className="flex items-center gap-1 text-sm w-full">
                    <span className="text-zinc-200 truncate flex-1 min-w-0">{a.title}</span>
                    {a.external_id && (
                      <span className="text-xs text-zinc-500 font-mono shrink-0">
                        {a.external_id.substring(0, 8)}
                      </span>
                    )}
                    <button
                      onClick={() => removeAlbum(i)}
                      className="p-0.5 text-zinc-500 hover:text-red-400 cursor-pointer shrink-0"
                    >
                      <X className="w-3 h-3" />
                    </button>
                  </div>
                ))}
                <div className="border-t border-zinc-700 pt-1">
                  <div className="flex gap-1">
                    <input
                      value={albumQuery}
                      onChange={(e) => setAlbumQuery(e.target.value)}
                      onKeyDown={(e) => {
                        if (e.key === "Enter") doAlbumSearch();
                      }}
                      placeholder={tModal("metadata.searchAlbum")}
                      className="bg-zinc-800 rounded px-2 py-1 text-sm flex-1 min-w-0 focus:outline-none focus:ring-1 focus:ring-green-500"
                    />
                    <button
                      onClick={doAlbumSearch}
                      disabled={albumSearching}
                      className="p-1 text-zinc-400 hover:text-white cursor-pointer"
                    >
                      {albumSearching ? (
                        <Loader2 className="w-3.5 h-3.5 animate-spin" />
                      ) : (
                        <Search className="w-3.5 h-3.5" />
                      )}
                    </button>
                  </div>
                  {albumResults.length > 0 && (
                    <div className="mt-1 border border-zinc-700 rounded-lg max-h-32 overflow-y-auto">
                      {albumResults.map((r, i) => {
                        const added = r.external_id
                          ? selectedAlbums.some((a) => a.external_id === r.external_id)
                          : selectedAlbums.some((a) => a.title === r.title && !a.external_id);
                        return (
                          <button
                            key={i}
                            onClick={() => {
                              addAlbum({
                                title: r.title || "",
                                external_id: r.external_id || "",
                                artist: r.artist || "",
                                source: r.source,
                              });
                            }}
                            className="w-full flex items-center gap-1 px-2 py-1 text-left text-sm hover:bg-zinc-700 cursor-pointer"
                          >
                            <span className="text-zinc-200 truncate min-w-0">{r.title}</span>
                            {!r.external_id && <X className="w-3.5 h-3.5 text-zinc-500 shrink-0" />}
                            {r.artist && (
                              <span className="text-xs text-zinc-500 shrink-0">({r.artist})</span>
                            )}
                            {r.external_id ? (
                              <span className="text-xs text-zinc-500 font-mono shrink-0 ml-auto">
                                {r.external_id.substring(0, 8)}
                              </span>
                            ) : (
                              <span className="text-xs text-green-400 shrink-0 ml-auto">
                                {tModal("metadata.clickToSelect")}
                              </span>
                            )}
                          </button>
                        );
                      })}
                    </div>
                  )}
                </div>
              </div>
            </div>
            {(["year", "genre"] as const).map((f) => (
              <div key={f} className="flex items-center gap-2">
                <span className="text-zinc-400 w-20 shrink-0 text-right">
                  {tModal(f === "year" ? "metadata.year" : "metadata.genre")}
                </span>
                <input
                  value={data.edit?.[f] ?? data.result?.[f] ?? (data.track?.[f] || "")}
                  onChange={(e) => onUpdate({ ...(data.edit ?? {}), [f]: e.target.value })}
                  className="bg-zinc-800 rounded px-2 py-0.5 text-sm flex-1 min-w-0 focus:outline-none focus:ring-1 focus:ring-green-500"
                />
              </div>
            ))}
            <div className="flex items-center gap-2">
              <span className="text-zinc-400 w-20 shrink-0 text-right">
                {tModal("metadata.label")}
              </span>
              <input
                value={data.edit?.version_label ?? data.track?.version_label ?? ""}
                onChange={(e) => onUpdate({ ...(data.edit ?? {}), version_label: e.target.value })}
                className="bg-zinc-800 rounded px-2 py-0.5 text-sm flex-1 min-w-0 focus:outline-none focus:ring-1 focus:ring-green-500"
                placeholder="e.g. FLAC 900kbps"
              />
            </div>
            {availableSources.length > 0 && (
              /* Same as above: hide ExternalID when no sources available */
              <div className="flex items-center gap-2">
                <span className="text-zinc-400 w-20 shrink-0 text-right">
                  {tModal("metadata.externalId")}
                </span>
                <ExtIDEditor
                  extIDValue={extIDValue}
                  setExtIDValue={setExtIDValue}
                  extIDSource={lookupSource}
                  setExtIDSource={setExtIDSource}
                  extIDError={extIDError}
                  clearExtIDError={clearExtIDError}
                  extIDSearching={extIDSearching}
                  disabled={reidentifying || saving}
                  handleExtIDSearch={handleExtIDSearch}
                  availableSources={availableSources}
                  orig={data?.result?.track_external_id ?? data?.track?.external_id ?? ""}
                  placeholder={tModal("metadata.externalIdPlaceholder")}
                />
              </div>
            )}
          </div>
        )}
        {saveError && <p className="text-sm text-red-400 mt-2">{saveError}</p>}
        {display && (missingArtist || missingAlbum) && (
          <p className="text-sm text-amber-400 mt-2">
            {tModal(
              missingArtist && missingAlbum
                ? "metadata.artistAndAlbumRequired"
                : missingArtist
                  ? "metadata.artistRequired"
                  : "metadata.albumRequired",
            )}
          </p>
        )}
        {data.result !== null && data.result !== undefined && (
          <button
            onClick={async () => {
              if (missingArtist || missingAlbum) return;
              setSaving(true);
              setSaveError("");
              try {
                const saveSource = confirmedIdentity.source;
                const artists = artistsToSave
                  .filter((a) => a.name?.trim())
                  .map((a) => ({
                    name: a.name?.trim() ?? "",
                    external_id: a.external_id || "",
                    source: a.source,
                  }));
                await api.metadata.save({
                  track_id: data.track?.id || "",
                  file_hash: data.result?.file_hash || data.track?.file_hash || "",
                  track_external_id: confirmedIdentity.id,
                  source: saveSource,
                  album_external_id: primaryAlbum.external_id ?? "",
                  title: keepMatchedMetadata
                    ? display.title || ""
                    : (data.edit?.title ?? data.result?.title ?? data.track?.title ?? ""),
                  album: primaryAlbum.title.trim(),
                  year: yearToSave,
                  genre: data.edit?.genre ?? display?.genre ?? "",
                  artists,
                  version_label: data.edit?.version_label ?? data.track?.version_label ?? "",
                  albums: albumsToSave.map((a) => ({
                    id: a.id || "",
                    title: a.title.trim(),
                    external_id: a.external_id || "",
                    artist: a.artist || "",
                    source: a.source || saveSource,
                  })),
                });
                onSaved?.();
                onClose();
              } catch (err) {
                setSaveError(apiErrorText(tModal, err));
              }
              setSaving(false);
            }}
            disabled={
              saving ||
              reidentifying ||
              extIDSearching ||
              extIDError ||
              missingArtist ||
              missingAlbum ||
              extIDValue !== confirmedIdentity.id ||
              extIDSource !== confirmedIdentity.source
            }
            className="mt-4 w-full py-2 rounded-lg text-sm bg-green-600 text-white hover:bg-green-500 disabled:opacity-50 cursor-pointer"
          >
            {saving ? tModal("metadata.saving") : tModal("metadata.save")}
          </button>
        )}
      </div>
    </div>
  );
}
