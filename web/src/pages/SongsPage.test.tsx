import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import type { SelectedTrack } from "../hooks/useTrackSelection";
import { useScan } from "../stores/scan";
import SongsPage from "./SongsPage";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("../components/TrackTable", () => ({
  default: ({
    header,
    tracks,
    emptyText,
    onSortChange,
    onPageChange,
    selected,
    onSelectRows,
  }: {
    header: ReactNode;
    tracks: SelectedTrack["row"][];
    emptyText: ReactNode;
    onSortChange: (value: "heat") => void;
    onPageChange: (page: number) => void;
    selected: ReadonlyMap<string, SelectedTrack>;
    onSelectRows: (rows: SelectedTrack[], checked: boolean) => void;
  }) => (
    <>
      {header}
      {tracks.length ? tracks.map((track) => <p key={track.id}>{track.title}</p>) : emptyText}
      <button onClick={() => onSortChange("heat")}>Sort</button>
      <button onClick={() => onPageChange(2)}>Next</button>
      <button onClick={() => onSelectRows([{ row: tracks[0], index: 0 }], true)}>
        Select first
      </button>
      <output>{[...selected.keys()].join(",")}</output>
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

it("keeps off-page selections on pagination and sort, but clears them after a scan", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const revision = useScan.getState().revision;
  const container = document.createElement("div");
  const root = createRoot(container);
  const fetchMock = vi.fn().mockImplementation(async (url: string) =>
    Response.json({
      items:
        new URL(url, "http://localhost").searchParams.get("page") === "2" ||
        useScan.getState().revision !== revision
          ? [{ id: "other", title: "Other track", duration: 100 }]
          : [{ id: "selected", title: "Selected track", duration: 100 }],
      total: 21,
    }),
  );
  vi.stubGlobal("fetch", fetchMock);
  const click = (label: string) =>
    act(async () => {
      [...container.querySelectorAll("button")].find((item) => item.textContent === label)!.click();
    });
  const selection = () => container.querySelector("output")?.textContent;

  try {
    await act(async () => root.render(<SongsPage />));
    await click("Select first");
    await click("Next");
    expect(container.textContent).toContain("Other track");
    expect(selection()).toBe("selected");
    await click("Sort");
    expect(selection()).toBe("selected");
    await click("Next");
    await act(async () => useScan.setState({ revision: revision + 1 }));
    expect(selection()).toBe("");
  } finally {
    await act(async () => root.unmount());
    useScan.setState({ revision });
    localStorage.removeItem("sonicore_track_sort");
    vi.unstubAllGlobals();
  }
});
