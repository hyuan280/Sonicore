import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { Image } from "lucide-react";
import { api, type CoverPreviewSource } from "../../api/client";
import { Button } from "../../components/ui/button";
import { Modal } from "../../components/ui/modal";
import { ERROR_CODES, getErrorI18nKey, type ApiError } from "../../i18n/errorCodes";
import { coverDimensions } from "../../lib/coverDimensions";

const imageTypes = [".jpg", ".jpeg", ".png", ".webp", "image/jpeg", "image/png", "image/webp"];
const maxBytes = 20 * 1024 * 1024;
const maxDimension = 5000;

type Candidate =
  | { source: "local"; url: string; file: File }
  | {
      source: CoverPreviewSource;
      url: string;
      id: string;
      expiresAt: number;
    };

interface TrackCoverModalProps {
  track: { id: string; title: string };
  onClose: () => void;
  onSaved: (imageId: string) => void;
}

export default function TrackCoverModal({ track, onClose, onSaved }: TrackCoverModalProps) {
  const { t } = useTranslation();
  const [ready, setReady] = useState(false);
  const [network, setNetwork] = useState(false);
  const [busy, setBusy] = useState<"load" | "candidate" | "save" | "savedPreview" | null>("load");
  const [loadAttempt, setLoadAttempt] = useState(0);
  const [candidates, setCandidates] = useState<Candidate[]>([]);
  const [selected, setSelected] = useState<Candidate | null>(null);
  const [current, setCurrent] = useState<Candidate | null>(null);
  const [initialCover, setInitialCover] = useState<string>();
  const [hasInitialCover, setHasInitialCover] = useState(false);
  const [savedCover, setSavedCover] = useState<string>();
  const [imageLoadFailed, setImageLoadFailed] = useState(false);
  const [notice, setNotice] = useState<{ text: string; error?: boolean }>();
  const controller = useRef<AbortController | null>(null);
  const input = useRef<HTMLInputElement>(null);
  const urls = useRef(new Set<string>());

  function previewURL(blob: Blob) {
    const url = URL.createObjectURL(blob);
    urls.current.add(url);
    return url;
  }

  useEffect(() => {
    const request = new AbortController();
    controller.current = request;
    void (async () => {
      try {
        const state = await api.data.coverState(track.id, request.signal);
        const image =
          state.cover_image_id && (await api.data.currentCover(track.id, request.signal));
        if (request.signal.aborted) return;
        setHasInitialCover(Boolean(state.cover_image_id));
        if (image) setInitialCover(previewURL(image));
        else if (state.cover_image_id) setImageLoadFailed(true);
        setNetwork(state.has_network_cover_source);
        setReady(true);
      } catch (err) {
        if (!request.signal.aborted) {
          const missing = (err as { code?: number }).code === ERROR_CODES.META_TRACK_NOT_FOUND;
          setNotice({ text: missing ? "cover.trackMissing" : "cover.loadFailed", error: true });
        }
      } finally {
        if (!request.signal.aborted) setBusy(null);
      }
    })();
    return () => {
      request.abort();
      // Server previews can be shared by another tab. Let their TTL expire.
      for (const url of urls.current) URL.revokeObjectURL(url);
      urls.current.clear();
    };
  }, [track.id, loadAttempt]);

  useEffect(() => {
    const remote = candidates
      .filter((candidate) => candidate.source !== "local")
      .filter((candidate) => candidate !== current);
    if (busy === "save" || remote.length === 0) return;
    const expire = () => {
      const expired = remote.filter((candidate) => candidate.expiresAt <= Date.now());
      if (!expired.length) return;
      for (const candidate of expired) {
        URL.revokeObjectURL(candidate.url);
        urls.current.delete(candidate.url);
      }
      setCandidates((items) =>
        items.filter((item) => !expired.some((candidate) => candidate === item)),
      );
      setSelected((item) => (expired.some((candidate) => candidate === item) ? current : item));
      if (expired.some((candidate) => candidate === selected)) {
        setNotice({ text: "cover.expired", error: true });
      }
    };
    const timer = window.setTimeout(
      expire,
      Math.max(0, Math.min(...remote.map((item) => item.expiresAt)) - Date.now()),
    );
    return () => window.clearTimeout(timer);
  }, [candidates, current, busy, selected]);

  function dropCandidate(candidate: Candidate) {
    URL.revokeObjectURL(candidate.url);
    urls.current.delete(candidate.url);
  }

  function addCandidate(candidate: Candidate) {
    // Keep one fetched candidate per source, plus any currently active image.
    for (const previous of candidates) {
      if (previous !== current && previous.source === candidate.source) {
        dropCandidate(previous);
      }
    }
    setCandidates((items) => [
      ...items.filter((item) => item === current || item.source !== candidate.source),
      candidate,
    ]);
    setSelected(candidate);
  }

  async function chooseFile(file: File) {
    const signal = controller.current?.signal;
    if (!file.size || file.size > maxBytes) {
      setNotice({ text: "cover.invalidImage", error: true });
      return;
    }
    setBusy("candidate");
    setNotice(undefined);
    let url: string | undefined;
    try {
      const dimensions = coverDimensions(await file.arrayBuffer());
      if (signal?.aborted) return;
      if (!dimensions || dimensions.some((size) => size < 1 || size > maxDimension))
        throw new Error();
      url = previewURL(file);
      const image = new window.Image();
      image.src = url;
      await image.decode();
      if (Math.max(image.naturalWidth, image.naturalHeight) > maxDimension) throw new Error();
      if (!signal?.aborted) addCandidate({ source: "local", file, url });
    } catch {
      if (url) {
        URL.revokeObjectURL(url);
        urls.current.delete(url);
      }
      if (!signal?.aborted) setNotice({ text: "cover.invalidImage", error: true });
    } finally {
      if (!signal?.aborted) setBusy(null);
    }
  }

  async function fetchCandidate(source: CoverPreviewSource) {
    const signal = controller.current?.signal;
    setBusy("candidate");
    setNotice(undefined);
    let downloading = false;
    try {
      const { id, ttl_ms } = await api.data.createCoverPreview(track.id, source, signal);
      const expiresAt = Date.now() + ttl_ms;
      if (ttl_ms <= 0) {
        setNotice({ text: "cover.expired", error: true });
        return;
      }
      downloading = true;
      const image = await api.data.coverPreview(track.id, id, signal);
      if (!image || signal?.aborted) throw new Error();
      if (expiresAt <= Date.now()) {
        setNotice({ text: "cover.expired", error: true });
        return;
      }
      addCandidate({ source, id, expiresAt, url: previewURL(image) });
    } catch (err) {
      if (!signal?.aborted) {
        const { status, code } = err as ApiError;
        let message = "cover.fetchFailed";
        if (code === ERROR_CODES.META_TRACK_NOT_FOUND) message = "cover.trackMissing";
        else if (
          code === ERROR_CODES.COVER_SOURCE_MISSING ||
          (code === undefined && status === 404 && !downloading)
        )
          message = source === "embedded" ? "cover.noEmbedded" : "cover.noNetwork";
        else if (code !== undefined) message = getErrorI18nKey(code) ?? message;
        else if (status === 404) message = "cover.expired";
        else if (status === 429) message = "errors.metadata.COVER_PREVIEW_BUSY";
        else if (status === 413) message = "errors.metadata.COVER_TOO_LARGE";
        else if (status === 422) message = "errors.metadata.COVER_INVALID_IMAGE";
        setNotice({ text: message, error: true });
      }
    } finally {
      if (!signal?.aborted) setBusy(null);
    }
  }

  function expireSelection(candidate: Candidate) {
    dropCandidate(candidate);
    setCandidates((items) => items.filter((item) => item !== candidate));
    setSelected(current);
    setNotice({ text: "cover.expired", error: true });
  }

  async function reloadCurrentImage(saved: boolean) {
    const signal = controller.current?.signal;
    setBusy("savedPreview");
    const image = await api.data.currentCover(track.id, signal);
    if (signal?.aborted) return;
    setImageLoadFailed(!image);
    if (image) {
      if (saved) setSavedCover(previewURL(image));
      else setInitialCover(previewURL(image));
      if (saved) setNotice({ text: "cover.saved" });
    } else if (saved) {
      setNotice({ text: "cover.savedPreviewFailed", error: true });
    }
    setBusy(null);
  }

  let statusText = notice?.text;
  let statusError = notice?.error;
  if (!statusText && imageLoadFailed) {
    statusText = current ? "cover.savedPreviewFailed" : "cover.loadFailed";
    statusError = true;
  }

  async function save() {
    if (!selected || selected === current) return;
    if (selected.source !== "local" && selected.expiresAt <= Date.now()) {
      expireSelection(selected);
      return;
    }
    setBusy("save");
    setNotice(undefined);
    const signal = controller.current?.signal;
    try {
      let imageId: string;
      try {
        const result = await api.data.saveCover(
          track.id,
          selected.source === "local" ? selected.file : selected.id,
        );
        imageId = result.cover_image_id;
      } catch (err) {
        const { status, code } = err as ApiError;
        let message = "cover.saveFailed";
        if (code === ERROR_CODES.COVER_PREVIEW_EXPIRED || status === 410) {
          expireSelection(selected);
          return;
        }
        if (code === ERROR_CODES.META_TRACK_NOT_FOUND) message = "cover.trackMissing";
        else if (
          code === ERROR_CODES.INVALID_BODY ||
          (code === undefined && (status === 400 || status === 413))
        )
          message = "cover.invalidImage";
        else if (code !== undefined) message = getErrorI18nKey(code) ?? message;
        setNotice({ text: message, error: true });
        return;
      }
      onSaved(imageId);
      if (signal?.aborted) return;
      setCurrent(selected);
      if (initialCover) {
        URL.revokeObjectURL(initialCover);
        urls.current.delete(initialCover);
        setInitialCover(undefined);
      }
      if (savedCover) {
        URL.revokeObjectURL(savedCover);
        urls.current.delete(savedCover);
      }
      setSavedCover(undefined);
      setNotice({ text: "cover.saved" });
      setImageLoadFailed(false);
      await reloadCurrentImage(true);
    } finally {
      if (!signal?.aborted) setBusy(null);
    }
  }

  return (
    <Modal
      title={t("metadata.changeCoverArt")}
      onClose={() => {
        if (busy !== "save") onClose();
      }}
    >
      <p className="mb-3 truncate text-sm text-zinc-400">{track.title}</p>
      <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
        {ready && !current && (
          <button
            type="button"
            disabled={!!busy}
            aria-pressed={!selected}
            onClick={() => {
              setSelected(null);
              setNotice(undefined);
            }}
            className={`rounded-lg border p-2 text-sm ${!selected ? "border-green-500" : "border-zinc-700"}`}
          >
            {initialCover ? (
              <img src={initialCover} alt="" className="aspect-square w-full object-contain" />
            ) : (
              <span className="flex aspect-square items-center justify-center text-zinc-500">
                <Image aria-hidden="true" />
              </span>
            )}
            <span className="block text-green-400">
              {t(hasInitialCover ? "cover.current" : "cover.noCover")}
            </span>
            {hasInitialCover && !initialCover && (
              <span className="block text-zinc-400">{t("cover.loadFailed")}</span>
            )}
          </button>
        )}
        {candidates.map((candidate) => {
          const isCurrent = current === candidate;
          const src = isCurrent ? savedCover : candidate.url;
          return (
            <button
              type="button"
              disabled={!!busy}
              aria-pressed={selected === candidate}
              key={candidate.url}
              onClick={() => {
                setSelected(candidate);
                setNotice(undefined);
              }}
              className={`rounded-lg border p-2 text-sm ${selected === candidate ? "border-green-500" : "border-zinc-700"}`}
            >
              {!src ? (
                <span className="flex aspect-square items-center justify-center text-zinc-500">
                  <Image aria-hidden="true" />
                </span>
              ) : (
                <img src={src} alt="" className="aspect-square w-full object-contain" />
              )}
              <span className="block">{t(`cover.${candidate.source}`)}</span>
              {isCurrent && <span className="block text-green-400">{t("cover.current")}</span>}
            </button>
          );
        })}
      </div>
      <div className="mt-4 flex flex-wrap gap-2">
        {ready && imageLoadFailed && (
          <Button
            variant="ghost"
            disabled={!!busy}
            onClick={() => void reloadCurrentImage(!!current)}
          >
            {t("cover.retry")}
          </Button>
        )}
        {!ready && !busy && notice?.text === "cover.loadFailed" && (
          <Button
            variant="ghost"
            onClick={() => {
              setBusy("load");
              setNotice(undefined);
              setLoadAttempt((attempt) => attempt + 1);
            }}
          >
            {t("cover.retry")}
          </Button>
        )}
        <input
          ref={input}
          type="file"
          accept={imageTypes.join(",")}
          hidden
          onChange={(e) => {
            const file = e.currentTarget.files?.[0];
            e.currentTarget.value = "";
            if (file) void chooseFile(file);
          }}
        />
        <Button variant="ghost" disabled={!ready || !!busy} onClick={() => input.current?.click()}>
          {t("cover.upload")}
        </Button>
        <Button
          variant="ghost"
          disabled={!ready || !!busy}
          onClick={() => void fetchCandidate("embedded")}
        >
          {t("cover.fetchEmbedded")}
        </Button>
        {network && (
          <Button variant="ghost" disabled={!!busy} onClick={() => void fetchCandidate("network")}>
            {t("cover.fetchNetwork")}
          </Button>
        )}
      </div>
      <div className="mt-4 flex items-center justify-between gap-3">
        <span
          role={statusError ? "alert" : "status"}
          className={statusError ? "text-sm text-red-400" : "text-sm text-zinc-400"}
        >
          {statusText ? t(statusText) : busy && t("cover.working")}
        </span>
        <Button disabled={!!busy || !selected || selected === current} onClick={() => void save()}>
          {t("cover.save")}
        </Button>
      </div>
    </Modal>
  );
}
