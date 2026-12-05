import { useLayoutEffect, useRef, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { Check, ListMusic, Plus } from "lucide-react";
import { usePlaylists, type Playlist, type PlaylistCreationError } from "../stores/playlists";

interface Props {
  items: { id: string; name: string; has: boolean }[];
  trackIds: string[];
  onAdd: (id: string) => void | Promise<void>;
  onCreated: (playlist: Playlist) => void;
  menu?: boolean;
  allowAlreadyAdded?: boolean;
  scrollPanel?: boolean;
  currentPlaylistName?: string;
}

export function PlaylistPicker({
  items,
  trackIds,
  onAdd,
  onCreated,
  menu,
  allowAlreadyAdded,
  scrollPanel,
  currentPlaylistName,
}: Props) {
  const { t } = useTranslation();
  const create = usePlaylists((s) => s.create);
  const [name, setName] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const [failed, setFailed] = useState<PlaylistCreationError | null>(null);
  const createButtonRef = useRef<HTMLButtonElement>(null);
  const restoreCreateFocus = useRef(false);
  const messages: Record<PlaylistCreationError, string> = {
    failed: "trackTable.createNewPlaylistFailed",
    duplicate: "playlist.nameExists",
    tooLarge: "playlist.creationTooLarge",
    tracksUnavailable: "playlist.creationTracksUnavailable",
  };
  let errorMessage = failed ? messages[failed] : null;
  if (failed === "duplicate") {
    const matching = items.filter((item) => item.name === name?.trim());
    if (
      currentPlaylistName === name?.trim() ||
      (matching.length > 0 && matching.every((item) => item.has && !allowAlreadyAdded))
    ) {
      errorMessage = "playlist.tracksAlreadyInSameName";
    } else if (matching.some((item) => !item.has || allowAlreadyAdded)) {
      errorMessage = "playlist.nameExistsInPicker";
    }
  }

  useLayoutEffect(() => {
    if (name !== null || !restoreCreateFocus.current) return;
    restoreCreateFocus.current = false;
    createButtonRef.current?.focus();
  }, [name]);

  const addToExisting = async (id: string) => {
    if (saving) return;
    setSaving(true);
    try {
      await onAdd(id);
    } catch (err) {
      console.warn("[playlist-picker] add to playlist failed", err);
    } finally {
      setSaving(false);
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const trimmed = name?.trim();
    if (!trimmed || saving || !trackIds.length) return;
    setFailed(null);
    setSaving(true);
    try {
      const result = await create(trimmed, trackIds);
      if (!result.playlist) {
        setFailed(result.error);
        return;
      }
      restoreCreateFocus.current = true;
      setName(null);
      onCreated(result.playlist);
    } catch (err) {
      console.warn("[playlist-picker] create playlist failed", err);
      setFailed("failed");
      return;
    } finally {
      setSaving(false);
    }
  };

  return (
    <>
      <div className={scrollPanel ? "shrink-0" : "min-h-0 overflow-y-auto overscroll-contain"}>
        {!items.length && (
          <p className="px-3 py-2 text-xs text-zinc-500">{t("trackTable.noPlaylistsYet")}</p>
        )}
        {items.map((p) => (
          <button
            key={p.id}
            type="button"
            role={menu ? "menuitem" : undefined}
            disabled={saving || (p.has && !allowAlreadyAdded)}
            onClick={() => addToExisting(p.id)}
            className="flex w-full items-center gap-2 px-3 py-1.5 text-left text-sm text-zinc-300 enabled:cursor-pointer enabled:hover:bg-zinc-700 disabled:text-zinc-600"
          >
            {p.has ? (
              <Check className="h-3.5 w-3.5 shrink-0 text-green-500" />
            ) : (
              <ListMusic className="h-3.5 w-3.5 shrink-0" />
            )}
            <span className="flex-1 truncate">{p.name}</span>
            {p.has && (
              <span className="shrink-0 text-xs text-zinc-500">{t("trackTable.added")}</span>
            )}
          </button>
        ))}
      </div>
      <div className="shrink-0 border-t border-zinc-700">
        {name === null ? (
          <button
            ref={createButtonRef}
            type="button"
            role={menu ? "menuitem" : undefined}
            disabled={saving}
            onClick={() => setName("")}
            className="flex w-full items-center gap-2 px-3 py-2 text-left text-sm text-green-400 enabled:cursor-pointer enabled:hover:bg-zinc-700 disabled:opacity-50"
          >
            <Plus className="h-4 w-4 shrink-0" aria-hidden="true" />
            {t("trackTable.createNewPlaylist")}
          </button>
        ) : (
          <form onSubmit={submit} className="px-2 py-1.5">
            <div className="flex flex-wrap items-center gap-1">
              <input
                autoFocus
                type="text"
                value={name}
                readOnly={saving}
                onChange={(e) => {
                  setName(e.target.value);
                  setFailed(null);
                }}
                onKeyDown={(e) => {
                  if (e.key === "Escape" && e.nativeEvent.isComposing) e.stopPropagation();
                }}
                aria-label={t("trackTable.playlistNamePlaceholder")}
                placeholder={t("trackTable.playlistNamePlaceholder")}
                className="min-w-0 flex-1 basis-24 rounded border border-zinc-600 bg-zinc-900 px-2 py-1 text-sm text-zinc-100 focus:border-green-500 focus:outline-none"
              />
              <button
                type="submit"
                disabled={saving || !name.trim() || !trackIds.length}
                className="shrink-0 whitespace-nowrap rounded px-1.5 py-1 text-sm text-green-400 enabled:cursor-pointer enabled:hover:bg-zinc-700 disabled:opacity-50"
              >
                {t("trackTable.add")}
              </button>
              <button
                type="button"
                disabled={saving}
                onClick={() => {
                  restoreCreateFocus.current = true;
                  setFailed(null);
                  setName(null);
                }}
                className="shrink-0 whitespace-nowrap rounded px-1.5 py-1 text-sm text-zinc-300 enabled:cursor-pointer enabled:hover:bg-zinc-700 disabled:opacity-50"
              >
                {t("playlist.cancel")}
              </button>
            </div>
            {errorMessage && (
              <p role="alert" className="mt-1 text-xs text-red-400">
                {t(errorMessage)}
              </p>
            )}
          </form>
        )}
      </div>
    </>
  );
}
