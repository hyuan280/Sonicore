import { useEffect, useState, useSyncExternalStore } from "react";
import { api } from "../api/client";
import { getLoginSession, subscribeToLoginSession } from "../api/loginSession";
import {
  favoriteWriteRevision,
  hasPendingFavoriteWrites,
  subscribeToFavoriteWrites,
} from "../api/favoriteWrites";

const empty = new Set<string>();

export function useTrackFavorites(ids: string[]) {
  const key = JSON.stringify([...new Set(ids)].sort());
  const session = useSyncExternalStore(subscribeToLoginSession, getLoginSession);
  const revision = useSyncExternalStore(subscribeToFavoriteWrites, favoriteWriteRevision);
  const pending = hasPendingFavoriteWrites();
  const [scope, setScope] = useState({ key, session });
  const [attempt, setAttempt] = useState(0);
  const [result, setResult] = useState<{
    scope: typeof scope;
    revision: number;
    attempt: number;
    ids?: Set<string>;
    failed: boolean;
  }>();
  // Reset before committing the render so A → B → A cannot reuse A's old result.
  if (scope.key !== key || scope.session !== session) {
    setScope({ key, session });
    setResult(undefined);
  }

  useEffect(() => {
    if (!session || key === "[]" || pending) return;
    const controller = new AbortController();
    const { signal } = controller;
    const publish = (ids: Set<string> | null) => {
      if (
        !signal.aborted &&
        session === getLoginSession() &&
        revision === favoriteWriteRevision()
      ) {
        setResult((previous) => ({
          scope,
          revision,
          attempt,
          ids: ids ?? (previous?.scope === scope ? previous.ids : undefined),
          failed: ids === null,
        }));
      }
    };
    api.user.checkFavorites(JSON.parse(key), signal, session).then(
      (data) => publish(new Set(Object.keys(data.favorites ?? {}))),
      () => publish(null),
    );
    return () => controller.abort();
  }, [key, session, scope, revision, pending, attempt]);

  const displayed = result?.scope === scope ? result : undefined;
  const current = !pending && displayed?.revision === revision && displayed.attempt === attempt;
  const disabled = !current || displayed.failed;
  return {
    session,
    favoriteIds: displayed?.ids ?? empty,
    disabled,
    failed: current && displayed.failed,
    retry: () => setAttempt((value) => value + 1),
    write: async (trackIds: string[], favorite: boolean) => {
      if (
        disabled ||
        !session ||
        getLoginSession() !== session ||
        revision !== favoriteWriteRevision()
      )
        return false;
      const update = favorite ? api.user.addFavorites : api.user.removeFavorites;
      await update("track", trackIds, session);
      return true;
    },
  };
}
