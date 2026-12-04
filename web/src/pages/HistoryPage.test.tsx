import { act, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { api } from "../api/client";
import HistoryPage from "./HistoryPage";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("../api/client", () => ({ api: { user: { history: vi.fn() } } }));
vi.mock("../components/TrackTable", () => ({
  default: ({
    header,
    emptyText,
    onSortChange,
  }: {
    header: ReactNode;
    emptyText: ReactNode;
    onSortChange: (sort: "recent") => void;
  }) => (
    <>
      {header}
      {emptyText}
      <button onClick={() => onSortChange("recent")}>Sort</button>
    </>
  ),
}));

it("loads once on mount, uses debounced search with the selected sort, and retries a failure", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.useFakeTimers();
  const history = vi.mocked(api.user.history);
  history.mockReset().mockResolvedValue({ items: [], total: 0 });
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
    await act(async () => root.render(<HistoryPage />));
    await act(async () => vi.advanceTimersByTimeAsync(500));
    expect(history).toHaveBeenCalledTimes(1);

    const input = container.querySelector("input")!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(input, "song");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await click("Sort");
    expect(history).toHaveBeenCalledTimes(2);
    expect(history.mock.lastCall?.[2]).toMatchObject({ q: "", sort: "recent" });

    history.mockRejectedValueOnce(new Error("History unavailable"));
    await act(async () => vi.advanceTimersByTimeAsync(500));
    expect(history).toHaveBeenCalledTimes(3);
    expect(history.mock.lastCall?.[2]).toMatchObject({ q: "song", sort: "recent" });
    expect(container.querySelector('[role="status"]')?.textContent).toContain(
      "common.errorLoadingPage",
    );

    await click("common.retry");
    expect(history).toHaveBeenCalledTimes(4);
    expect(history.mock.lastCall?.[2]).toMatchObject({ q: "song", sort: "recent" });
    expect(container.textContent).toContain("trackTable.noHistoryYet");
  } finally {
    await act(async () => root.unmount());
    localStorage.removeItem("sonicore_track_sort");
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
});
