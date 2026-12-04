import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import FavoritesPage from "./FavoritesPage";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("../components/TrackTable", () => ({
  default: ({
    header,
    emptyText,
    onSortChange,
  }: {
    header: ReactNode;
    emptyText: ReactNode;
    onSortChange: (sort: "heat") => void;
  }) => (
    <>
      {header}
      {emptyText}
      <button onClick={() => onSortChange("heat")}>Sort</button>
    </>
  ),
}));

it("loads once on mount and retries the sorted search after an HTTP error", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  const fetchMock = vi.fn().mockImplementation(async () => Response.json({ items: [], total: 0 }));
  vi.stubGlobal("fetch", fetchMock);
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
    await act(async () => root.render(<FavoritesPage />));
    await act(async () => vi.advanceTimersByTimeAsync(500));
    expect(fetchMock).toHaveBeenCalledTimes(1);

    const input = container.querySelector("input")!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(input, "song");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click("Sort");
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock.mock.lastCall?.[0]).toBe(
      "/api/user/favorites/list?type=track&page=1&per_page=20&sort=heat",
    );

    const searchUrl = "/api/user/favorites/list?type=track&page=1&per_page=20&q=song&sort=heat";
    fetchMock.mockResolvedValueOnce(Response.json({ error: "Unavailable" }, { status: 500 }));
    await act(async () => vi.advanceTimersByTimeAsync(500));
    expect(fetchMock).toHaveBeenCalledTimes(3);
    expect(fetchMock.mock.lastCall?.[0]).toBe(searchUrl);
    expect(container.querySelector('[role="status"]')?.textContent).toContain(
      "common.errorLoadingPage",
    );
    expect(container.textContent).not.toContain("trackTable.noFavoritesYet");

    await click("common.retry");
    expect(fetchMock).toHaveBeenCalledTimes(4);
    expect(fetchMock.mock.lastCall?.[0]).toBe(searchUrl);
    expect(container.textContent).toContain("trackTable.noFavoritesYet");
  } finally {
    await act(async () => root.unmount());
    localStorage.removeItem("sonicore_track_sort");
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
});
