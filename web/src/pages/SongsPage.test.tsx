import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import SongsPage from "./SongsPage";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("../components/TrackTable", () => ({
  default: ({
    header,
    tracks,
    emptyText,
    onSortChange,
  }: {
    header: ReactNode;
    tracks: { id: string; title: string }[];
    emptyText: ReactNode;
    onSortChange: (value: "heat") => void;
  }) => (
    <>
      {header}
      {tracks.length ? tracks.map((track) => <p key={track.id}>{track.title}</p>) : emptyText}
      <button onClick={() => onSortChange("heat")}>Sort</button>
    </>
  ),
}));

it.each(["HTTP error", "network error"])(
  "shows a retry after a sorting request fails with an %s",
  async (failure) => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        Response.json({ items: [{ id: "old", title: "Old track" }], total: 1 }),
      );
    let failSort!: () => void;
    fetchMock.mockImplementationOnce(
      () =>
        new Promise<Response>((resolve, reject) => {
          failSort = () => {
            if (failure === "HTTP error")
              resolve(Response.json({ error: "Unavailable" }, { status: 500 }));
            else reject(new TypeError("Network unavailable"));
          };
        }),
    );
    fetchMock.mockResolvedValueOnce(
      Response.json({ items: [{ id: "new", title: "Sorted track" }], total: 1 }),
    );
    vi.stubGlobal("fetch", fetchMock);
    const container = document.createElement("div");
    const root = createRoot(container);
    const button = (label: string) =>
      [...container.querySelectorAll("button")].find((item) => item.textContent === label)!;

    try {
      await act(async () => root.render(<SongsPage />));
      const play = button("player.playCurrentPage");
      expect(play.disabled).toBe(false);
      await act(async () => button("Sort").click());
      expect(button("player.playCurrentPage")).toBe(play);
      expect(play.disabled).toBe(true);
      expect(container.textContent).toContain("common.loading");

      await act(async () => failSort());
      expect(container.querySelector('[role="status"]')?.textContent).toContain(
        "common.errorLoadingPage",
      );
      expect(container.textContent).not.toContain("trackTable.noSongsFound");
      await act(async () => button("common.retry").click());
      expect(fetchMock.mock.lastCall?.[0]).toBe("/api/data/tracks?page=1&per_page=20&sort=heat");
      expect(container.textContent).toContain("Sorted track");
      expect(play.disabled).toBe(false);
    } finally {
      await act(async () => root.unmount());
      localStorage.removeItem("sonicore_track_sort");
      vi.unstubAllGlobals();
    }
  },
);
