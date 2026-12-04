import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { beginLoginSession, clearLoginSession } from "../api/loginSession";
import TrackTable from "./TrackTable";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("./TrackContextMenu", () => ({ default: () => <div role="menu" /> }));

it("offers sorting between the page indicator and previous-page button", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const container = document.createElement("div");
  document.body.append(container);
  const root = createRoot(container);
  const onSortChange = vi.fn();
  try {
    await act(async () => {
      root.render(
        <TrackTable
          tracks={[]}
          page={2}
          perPage={20}
          total={50}
          onPageChange={() => {}}
          sort="heat"
          onSortChange={onSortChange}
          onPlay={() => {}}
          multi={false}
          selected={new Set()}
          onMultiToggle={() => {}}
          onToggleSelect={() => {}}
        />,
      );
    });
    const trigger = container.querySelector<HTMLButtonElement>(
      'button[aria-label="trackTable.sort: songs.sortHeat"]',
    )!;
    expect(trigger.textContent?.trim()).toBe("songs.sortHeat");
    const dropdown = trigger.parentElement;
    expect(dropdown?.previousElementSibling?.previousElementSibling?.textContent).toBe("2 / 3");
    expect(dropdown?.nextElementSibling?.nextElementSibling?.textContent).toBe("trackTable.prev");
    await act(async () => trigger.click());
    const options = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')];
    const checked = options.find((option) => option.getAttribute("aria-checked") === "true");
    expect(checked?.textContent).toBe("songs.sortHeat");
    expect(document.activeElement).toBe(checked);
    const plays = options.find((option) => option.textContent === "songs.sortPlays");
    await act(async () => {
      checked!.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
    });
    expect(document.activeElement).toBe(plays);
    await act(async () => plays!.click());
    expect(onSortChange).toHaveBeenCalledWith("plays");
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(trigger);
    await act(async () => trigger.click());
    await act(async () => {
      document.activeElement?.dispatchEvent(
        new KeyboardEvent("keydown", { key: "Escape", bubbles: true }),
      );
    });
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(trigger);
  } finally {
    await act(async () => root.unmount());
    container.remove();
    vi.unstubAllGlobals();
  }
});

it("passes the page and full-list indices when playing a track on a later client-side page", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const container = document.createElement("div");
  const root = createRoot(container);
  const onPlay = vi.fn();
  try {
    await act(async () => {
      root.render(
        <TrackTable
          tracks={Array.from({ length: 21 }, (_, index) => ({
            id: String(index + 1),
            title: `Track ${index + 1}`,
            duration: 100,
          }))}
          perPage={20}
          onPlay={onPlay}
          multi={false}
          selected={new Set()}
          onMultiToggle={() => {}}
          onToggleSelect={() => {}}
        />,
      );
    });
    const next = [...container.querySelectorAll("button")].find(
      (button) => button.textContent === "trackTable.next",
    );
    await act(async () => next!.click());
    const title = [...container.querySelectorAll("span")].find(
      (span) => span.textContent === "Track 21",
    );
    await act(async () => title!.click());
    expect(onPlay).toHaveBeenCalledWith(0, 20);
  } finally {
    await act(async () => root.unmount());
    vi.unstubAllGlobals();
  }
});

it("discards an open context menu when its track leaves the displayed page", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  const container = document.createElement("div");
  const root = createRoot(container);
  const renderPage = (page: number, id: string) =>
    root.render(
      <TrackTable
        tracks={[{ id, title: `Track ${id}`, duration: 100 }]}
        page={page}
        perPage={1}
        total={2}
        onPageChange={() => {}}
        onPlay={() => {}}
        multi={false}
        selected={new Set()}
        onMultiToggle={() => {}}
        onToggleSelect={() => {}}
      />,
    );

  try {
    await act(async () => renderPage(1, "a"));
    const title = [...container.querySelectorAll("span")].find(
      (node) => node.textContent === "Track a",
    );
    expect(title).toBeDefined();
    await act(async () => {
      title!.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true }));
    });
    expect(container.querySelector('[role="menu"]')).not.toBeNull();

    await act(async () => renderPage(2, "b"));
    expect(container.querySelector('[role="menu"]')).toBeNull();
    await act(async () => renderPage(1, "a"));
    expect(container.querySelector('[role="menu"]')).toBeNull();
  } finally {
    await act(async () => root.unmount());
    vi.unstubAllGlobals();
  }
});

it("keeps the row hearts visible while a favorite write is pending", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  localStorage.setItem("token", "test-token");
  beginLoginSession();
  let finishWrite!: (response: Response) => void;
  const fetchMock = vi.fn().mockResolvedValueOnce(Response.json({ favorites: { a: true } }));
  fetchMock.mockReturnValueOnce(new Promise<Response>((resolve) => (finishWrite = resolve)));
  fetchMock.mockResolvedValueOnce(Response.json({ favorites: { a: true, b: true } }));
  vi.stubGlobal("fetch", fetchMock);
  const container = document.createElement("div");
  const root = createRoot(container);

  try {
    await act(async () => {
      root.render(
        <TrackTable
          tracks={[
            { id: "a", title: "Track a", duration: 100 },
            { id: "b", title: "Track b", duration: 100 },
          ]}
          onPlay={() => {}}
          multi={false}
          selected={new Set()}
          onMultiToggle={() => {}}
          onToggleSelect={() => {}}
        />,
      );
    });
    const filledHeart = container.querySelector<HTMLButtonElement>(
      'button[title="player.removeFromFavorites"]',
    )!;
    const emptyHeart = container.querySelector<HTMLButtonElement>(
      'button[title="player.addToFavorites"]',
    )!;
    await act(async () => emptyHeart.click());
    for (const heart of [filledHeart, emptyHeart]) {
      expect(container.contains(heart)).toBe(true);
      expect(heart.disabled).toBe(true);
      expect(heart.className).not.toContain("disabled:opacity-");
    }
    expect(filledHeart.querySelector(".fill-current")).not.toBeNull();
    await act(async () => finishWrite(Response.json({})));
    expect(emptyHeart.disabled).toBe(false);
    expect(emptyHeart.querySelector(".fill-current")).not.toBeNull();
  } finally {
    await act(async () => root.unmount());
    clearLoginSession();
    vi.unstubAllGlobals();
  }
});
