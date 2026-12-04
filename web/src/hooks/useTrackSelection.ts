import { useCallback, useState } from "react";
import type { TrackRow } from "../components/TrackTable";

export interface SelectedTrack {
  row: TrackRow;
  index: number;
}

export function useTrackSelection() {
  const [multi, setMulti] = useState(false);
  // Keep the row data for queue actions even after the current page is replaced.
  const [selected, setSelected] = useState(() => new Map<string, SelectedTrack>());

  const clearSelection = useCallback(() => setSelected(new Map()), []);

  const removeSelection = (ids: string[]) => {
    setSelected((previous) => {
      const next = new Map(previous);
      for (const id of ids) next.delete(id);
      return next;
    });
  };

  const onSelectRows = (rows: SelectedTrack[], checked: boolean) => {
    if (!checked) {
      removeSelection(rows.map(({ row }) => row.id));
      return;
    }
    setSelected((previous) => {
      const next = new Map(previous);
      for (const entry of rows) next.set(entry.row.id, entry);
      return next;
    });
  };

  const onMultiToggle = () => {
    setMulti(!multi);
    if (multi) clearSelection();
  };

  return { multi, selected, onMultiToggle, onSelectRows, clearSelection, removeSelection };
}
