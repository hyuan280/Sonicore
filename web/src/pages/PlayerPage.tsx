import { usePlayer } from "../stores/player";
import { useTranslation } from "react-i18next";
import { Button } from "../components/ui/button";
import { SkipForward, Music, Play } from "lucide-react";
import { Link } from "react-router-dom";
import { ROUTES } from "../lib/constants";
import { formatDuration, performerNames, coverImageUrl } from "../lib/utils";
import ArtistLink from "../components/ArtistLink";

export default function PlayerPage() {
  const { t } = useTranslation();
  const ps = usePlayer();

  const modeLabels: Record<"normal" | "all" | "one" | "shuffle", string> = {
    normal: t("player.modeNormal"),
    all: t("player.modeRepeatAll"),
    one: t("player.modeRepeatOne"),
    shuffle: t("player.modeShuffle"),
  };

  return (
    <div className="p-6 space-y-6 pb-24">
      <div className="flex items-center justify-between">
        <h1 className="text-2xl font-bold">{t("player.playerQueue")}</h1>
        <div className="flex gap-2">
          <Button variant="ghost" size="sm" onClick={ps.clearQueue}>
            {t("player.clear")}
          </Button>
        </div>
      </div>

      <div className="space-y-1">
        <div className="flex items-center text-xs text-zinc-500 px-4 py-2 border-b border-zinc-800">
          <span className="w-8">{t("trackTable.number")}</span>
          <span className="flex-1">{t("player.title")}</span>
          <span className="w-16 text-right">{t("player.duration")}</span>
        </div>
        {ps.queue.map((t, i) => {
          return (
            <div
              key={t.id + i}
              className={`flex items-center px-4 py-2 rounded-lg cursor-pointer group ${i === ps.queueIdx ? "bg-green-600/10" : "hover:bg-zinc-800/50"}`}
              onClick={() => ps.playIndex(i)}
            >
              <span
                className={`w-8 text-sm ${i === ps.queueIdx ? "text-green-500" : "text-zinc-500"} group-hover:hidden`}
              >
                {i + 1}
              </span>
              <Play
                className={`w-4 h-4 hidden group-hover:block mr-4 ${i === ps.queueIdx ? "text-green-500" : "text-green-500"}`}
              />
              <div className="w-10 h-10 rounded bg-zinc-800 flex-shrink-0 overflow-hidden mr-3">
                {t.cover_image_id ? (
                  <img
                    src={coverImageUrl(t.cover_image_id, 64, t.coverRevision)}
                    alt=""
                    className="w-full h-full object-cover"
                  />
                ) : (
                  <div className="w-full h-full flex items-center justify-center">
                    <Music className="w-4 h-4 text-zinc-600" />
                  </div>
                )}
              </div>
              <div className="flex-1 min-w-0">
                <span
                  className={`text-sm truncate block ${i === ps.queueIdx ? "text-green-500" : ""}`}
                >
                  {t.title}
                </span>
                <span className="text-xs text-zinc-500 truncate block">
                  <ArtistLink artists={t.artists} />
                  {t.albums?.[0]?.title
                    ? ` — ${
                        t.albums[0].id ? (
                          <Link
                            to={`${ROUTES.albums}/${t.albums[0].id}`}
                            className="hover:text-white transition-colors"
                            onClick={(e) => e.stopPropagation()}
                          >
                            {t.albums[0].title}
                          </Link>
                        ) : (
                          t.albums[0].title
                        )
                      }`
                    : ""}
                </span>
              </div>
              <span className="w-16 text-right text-sm text-zinc-400">
                {formatDuration(t.duration)}
              </span>
            </div>
          );
        })}
        {ps.queue.length === 0 && (
          <p className="text-zinc-500 text-center py-12">{t("player.queueIsEmpty")}</p>
        )}
      </div>

      <div className="flex gap-2 items-center">
        <span className="text-sm text-zinc-400">{t("player.loopLabel")}</span>
        {(["normal", "all", "one", "shuffle"] as const).map((m) => (
          <Button
            key={m}
            variant={ps.mode === m ? "primary" : "ghost"}
            size="sm"
            onClick={() => ps.cycleMode()}
          >
            {modeLabels[m]}
          </Button>
        ))}
      </div>
    </div>
  );
}
