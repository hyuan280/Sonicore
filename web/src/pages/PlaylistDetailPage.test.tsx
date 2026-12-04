import { act } from "react";
import { createRoot } from "react-dom/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { expect, it, vi } from "vitest";
import { api } from "../api/client";
import type { PlaylistDetailResponse } from "../types";
import PlaylistDetailPage from "./PlaylistDetailPage";

vi.mock("react-i18next", () => ({
  useTranslation: () => ({
    t: (key: string, options?: { count?: number }) =>
      key === "trackTable.selected" ? `${key}:${options?.count}` : key,
  }),
}));

it.each(["single", "batch"])(
  "removes %s selections from the table before the playlist refresh completes",
  async (mode) => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    vi.stubGlobal("confirm", () => true);
    const tracks = Array.from({ length: 21 }, (_, index) => ({
      id: `track-${index + 1}`,
      title: `Song ${index + 1}`,
      duration: 100,
      suffix: "mp3",
      file_format: "mp3",
      heat: 0,
      play_count: 0,
      last_played_at: null,
    }));
    const remaining = mode === "batch" ? [] : tracks.slice(0, 20);
    let finishRefresh!: (playlist: PlaylistDetailResponse) => void;
    const refresh = new Promise<PlaylistDetailResponse>((resolve) => (finishRefresh = resolve));
    vi.spyOn(api.user, "getPlaylist")
      .mockResolvedValueOnce({ name: "Mix", tracks })
      .mockReturnValueOnce(refresh);
    const remove = vi.spyOn(api.user, "removeTracksFromPlaylist").mockResolvedValue({});
    const container = document.createElement("div");
    const root = createRoot(container);
    const button = (label: string) =>
      [...container.querySelectorAll("button")].find((item) => item.textContent?.trim() === label);
    const selectPage = () =>
      container.querySelector<HTMLInputElement>('[aria-label="trackTable.selectCurrentPage"]')!;
    const findSong = (title: string) =>
      [...container.querySelectorAll("span")].find((span) => span.textContent === title);

    try {
      await act(async () => {
        root.render(
          <MemoryRouter initialEntries={["/playlists/mix"]}>
            <Routes>
              <Route path="/playlists/:id" element={<PlaylistDetailPage />} />
            </Routes>
          </MemoryRouter>,
        );
      });
      await act(async () => button("trackTable.select")!.click());
      await act(async () => selectPage().click());
      await act(async () => button("trackTable.next")!.click());
      await act(async () => selectPage().click());
      expect(button("trackTable.selected:21")).toBeDefined();

      await act(async () => {
        if (mode === "batch") button("trackTable.remove")!.click();
        else
          findSong("Song 21")!
            .closest(".group")!
            .querySelector<HTMLButtonElement>('[aria-label="trackTable.remove"]')!
            .click();
      });
      expect(remove).toHaveBeenCalledWith(
        "mix",
        mode === "batch" ? tracks.map((track) => track.id) : ["track-21"],
      );
      // The GET is still pending: removed rows must already be impossible to reselect.
      expect(findSong("Song 21")).toBeUndefined();
      expect(
        button(mode === "batch" ? "trackTable.select" : "trackTable.selected:20"),
      ).toBeDefined();
      if (mode === "batch") expect(selectPage().disabled).toBe(true);
      else expect(selectPage().checked).toBe(true);

      await act(async () => finishRefresh({ name: "Mix", tracks: remaining }));
      expect(findSong("Song 21")).toBeUndefined();
    } finally {
      await act(async () => root.unmount());
      vi.restoreAllMocks();
      vi.unstubAllGlobals();
    }
  },
);
