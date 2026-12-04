import { useState } from "react";

const storageKey = "sonicore_track_sort";

export const trackSortOptions = [
  { value: "", label: "songs.sortDefault" },
  { value: "heat", label: "songs.sortHeat" },
  { value: "plays", label: "songs.sortPlays" },
  { value: "recent", label: "songs.sortRecent" },
] as const;

export type TrackSort = (typeof trackSortOptions)[number]["value"];

export function useTrackSort() {
  const [sort, setSort] = useState<TrackSort>(() => {
    try {
      const stored = localStorage.getItem(storageKey);
      return trackSortOptions.find(({ value }) => value === stored)?.value ?? "";
    } catch {
      return "";
    }
  });

  const saveSort = (value: TrackSort) => {
    setSort(value);
    try {
      localStorage.setItem(storageKey, value);
    } catch {
      // Keep the selection usable when browser storage is unavailable.
    }
  };

  return [sort, saveSort] as const;
}
