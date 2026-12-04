import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { expect, it, vi } from "vitest";
import { api } from "../api/client";
import type { AlbumDetailResponse } from "../types";
import AlbumDetailPage from "./AlbumDetailPage";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("../api/client", () => ({ api: { data: { album: vi.fn() } } }));
vi.mock("../components/TrackTable", () => ({
  default: ({
    header,
    emptyText,
    total,
    onSortChange,
  }: {
    header: ReactNode;
    emptyText: ReactNode;
    total: number;
    onSortChange: (sort: "heat") => void;
  }) => (
    <>
      {header}
      <output aria-label="Total tracks">{total}</output>
      {emptyText}
      <button onClick={() => onSortChange("heat")}>Sort</button>
    </>
  ),
}));

const emptyAlbum: AlbumDetailResponse = {
  album: {
    id: "album",
    title: "Album",
    artist: "",
    artist_id: "",
    year: 0,
    genre: "",
    duration: 0,
    cover_image_id: null,
    country: "",
  },
  tracks: null,
  page: 1,
  per_page: 20,
  total: 0,
};

it.each(["initial load", "sort change"])(
  "shows a retry after a failed album %s",
  async (scenario) => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    const load = vi.mocked(api.data.album);
    load.mockReset().mockResolvedValue(emptyAlbum);
    if (scenario === "sort change") load.mockResolvedValueOnce({ ...emptyAlbum, total: 30 });
    load.mockRejectedValueOnce(new Error("Album unavailable"));
    const container = document.createElement("div");
    const root = createRoot(container);
    const click = (label: string) => {
      const button = [...container.querySelectorAll("button")].find(
        (item) => item.textContent === label,
      );
      expect(button).toBeDefined();
      return act(async () => button!.click());
    };

    try {
      await act(async () => {
        root.render(
          <MemoryRouter initialEntries={["/albums/album"]}>
            <Routes>
              <Route path="/albums/:albumId" element={<AlbumDetailPage />} />
            </Routes>
          </MemoryRouter>,
        );
      });
      if (scenario === "sort change") {
        expect(container.querySelector("output")?.textContent).toBe("30");
        await click("Sort");
        expect(container.querySelector("output")?.textContent).toBe("0");
      }
      expect(container.querySelector('[role="status"]')?.textContent).toContain(
        "common.errorLoadingPage",
      );
      expect(container.textContent).not.toContain("trackTable.noTracksAlbum");

      await click("common.retry");
      expect(load).toHaveBeenLastCalledWith(
        "album",
        1,
        20,
        scenario === "sort change" ? "heat" : "",
        expect.any(AbortSignal),
      );
      expect(container.textContent).toContain("trackTable.noTracksAlbum");
    } finally {
      await act(async () => root.unmount());
      localStorage.removeItem("sonicore_track_sort");
      vi.unstubAllGlobals();
    }
  },
);
