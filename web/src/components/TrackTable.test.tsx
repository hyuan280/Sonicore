import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { beginLoginSession, clearLoginSession } from "../api/loginSession";
import { useTrackSelection } from "../hooks/useTrackSelection";
import { usePlayer } from "../stores/player";
import TrackTable, { type TrackRow } from "./TrackTable";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
const { captureMenuClose } = vi.hoisted(() => ({ captureMenuClose: vi.fn() }));
vi.mock("./TrackContextMenu", () => ({
  default: ({ track, onClose }: { track: TrackRow; onClose: () => void }) => {
    captureMenuClose(onClose);
    return <div role="menu">{track.title}</div>;
  },
}));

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
          selected={new Map()}
          onMultiToggle={() => {}}
          onSelectRows={() => {}}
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
          selected={new Map()}
          onMultiToggle={() => {}}
          onSelectRows={() => {}}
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
        selected={new Map()}
        onMultiToggle={() => {}}
        onSelectRows={() => {}}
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
    const closeOldMenu = captureMenuClose.mock.lastCall![0];

    await act(async () => renderPage(2, "b"));
    expect(container.querySelector('[role="menu"]')).toBeNull();
    await act(async () => renderPage(1, "a"));
    expect(container.querySelector('[role="menu"]')).toBeNull();
    await act(async () => renderPage(2, "b"));
    const nextTitle = [...container.querySelectorAll("span")].find(
      (node) => node.textContent === "Track b",
    )!;
    await act(async () => {
      nextTitle.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true }));
    });
    await act(async () => closeOldMenu());
    expect(container.querySelector('[role="menu"]')?.textContent).toBe("Track b");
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
          selected={new Map()}
          onMultiToggle={() => {}}
          onSelectRows={() => {}}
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

it("uses selections from all pages for batch actions while select-all only affects the current page", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  localStorage.setItem("token", "test-token");
  beginLoginSession();
  let finishPlaylistLoad!: (response: Response) => void;
  let delayedPlaylistLoad: Promise<Response> | undefined;
  let finishCreate!: (response: Response) => void;
  let delayedCreate: Promise<Response> | undefined;
  const fetchMock = vi.fn(async (url: string, options?: RequestInit) => {
    if (url === "/api/user/favorites/check") {
      const { ids } = JSON.parse(String(options?.body));
      return Response.json({ favorites: ids.includes("b") ? { b: true } : {} });
    }
    if (url === "/api/user/playlists") {
      if (options?.method === "POST") {
        return (
          delayedCreate ?? Response.json({ id: "created", ...JSON.parse(String(options.body)) })
        );
      }
      if (delayedPlaylistLoad) return delayedPlaylistLoad;
      return Response.json({ items: [{ id: "mix", name: "Mix", track_ids: ["b"] }] });
    }
    return Response.json({});
  });
  vi.stubGlobal("fetch", fetchMock);
  const originalAddToQueue = usePlayer.getState().addToQueue;
  const addToQueue = vi.fn().mockResolvedValue(true);
  usePlayer.setState({ addToQueue });
  const container = document.createElement("main");
  document.body.append(container);
  Object.defineProperty(container, "clientWidth", { value: 240 });
  vi.spyOn(container, "getBoundingClientRect").mockReturnValue(new DOMRect(220, 0, 240, 600));
  const root = createRoot(container);
  const rows: TrackRow[] = [
    { id: "history-a", trackId: "a", title: "Track A", duration: 100 },
    { id: "history-b", trackId: "b", title: "Track B", duration: 200 },
  ];

  function PagedTable({ page, perPage }: { page: number; perPage: number }) {
    const { multi, selected, onMultiToggle, onSelectRows } = useTrackSelection();
    return (
      <TrackTable
        tracks={rows.slice((page - 1) * perPage, page * perPage)}
        page={page}
        perPage={perPage}
        total={2}
        onPageChange={() => {}}
        onPlay={() => {}}
        multi={multi}
        selected={selected}
        onMultiToggle={onMultiToggle}
        onSelectRows={onSelectRows}
      />
    );
  }

  const button = (label: string) =>
    [...container.querySelectorAll("button")].find((item) => item.textContent?.trim() === label);
  const selectPage = () =>
    container.querySelector<HTMLInputElement>('[aria-label="trackTable.selectCurrentPage"]')!;
  const renderPage = (page: number, perPage = 1) =>
    act(async () => root.render(<PagedTable page={page} perPage={perPage} />));
  const selectTrack = (title: string) => {
    const label = [...container.querySelectorAll("span")].find(
      (span) => span.textContent === title,
    );
    const cover = label?.closest(".group")?.firstElementChild?.firstElementChild as HTMLElement;
    return act(async () => cover.click());
  };
  const requestBody = (path: string) => {
    const request = fetchMock.mock.calls.findLast(([url]) => url === path);
    return JSON.parse(String(request?.[1]?.body));
  };

  try {
    // Select in reverse page order. Check that the visible page is not implicitly selected.
    await renderPage(2);
    await act(async () => button("trackTable.select")!.click());
    await act(async () => selectPage().click());
    await renderPage(1);
    expect(selectPage().checked).toBe(false);
    expect(button("trackTable.unfavorite")?.disabled).toBe(false);
    expect(requestBody("/api/user/favorites/check")).toEqual({ ids: ["a", "b"] });

    await act(async () => selectPage().click());
    expect(selectPage().checked).toBe(true);
    await act(async () => button("trackTable.queue")!.click());
    expect(addToQueue).toHaveBeenCalledWith([
      expect.objectContaining({ id: "a", title: "Track A", duration: 100 }),
      expect.objectContaining({ id: "b", title: "Track B", duration: 200 }),
    ]);
    await act(async () => button("trackTable.playlist")!.click());
    await act(async () => button("Mix")!.click());
    expect(requestBody("/api/user/playlists/mix/tracks/add")).toEqual({ track_ids: ["a", "b"] });
    await act(async () => button("trackTable.favorite")!.click());
    expect(requestBody("/api/user/favorites/add")).toEqual({
      item_type: "track",
      item_ids: ["a", "b"],
    });

    await act(async () => selectPage().click());
    expect(selectPage().checked).toBe(false);
    await renderPage(2);
    expect(selectPage().checked).toBe(true);
    await act(async () => button("trackTable.selected")!.click());
    expect(button("trackTable.queue")).toBeUndefined();

    // Select in reverse row order on a single page, too.
    await renderPage(1, 2);
    await act(async () => button("trackTable.select")!.click());
    await selectTrack("Track B");
    await selectTrack("Track A");
    await act(async () => button("trackTable.queue")!.click());
    expect(addToQueue).toHaveBeenLastCalledWith([
      expect.objectContaining({ id: "a" }),
      expect.objectContaining({ id: "b" }),
    ]);
    await act(async () => button("trackTable.playlist")!.click());
    await act(async () => button("Mix")!.click());
    expect(requestBody("/api/user/playlists/mix/tracks/add")).toEqual({ track_ids: ["a", "b"] });

    const playlistTrigger = button("trackTable.playlist")!;
    const anchorBounds = vi.spyOn(playlistTrigger.parentElement!, "getBoundingClientRect");
    anchorBounds.mockReturnValue(new DOMRect(390, 0, 60, 28));
    await act(async () => playlistTrigger.click());
    const create = button("trackTable.createNewPlaylist")!;
    const list = button("Mix")!.parentElement!;
    expect(list.parentElement?.style.left).toBe("-162px");
    expect(list.parentElement?.style.width).toBe("224px");
    expect(list.classList.contains("overflow-y-auto")).toBe(true);
    expect(list.contains(create)).toBe(false);
    await act(async () => create.click());
    expect(button("trackTable.add")?.disabled).toBe(true);
    await act(async () => button("playlist.cancel")!.click());
    await act(async () => button("trackTable.createNewPlaylist")!.click());
    const name = container.querySelector<HTMLInputElement>(
      'input[placeholder="trackTable.playlistNamePlaceholder"]',
    )!;
    await act(async () => {
      const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
      setValue.call(name, "  Road Trip  ");
      name.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => button("trackTable.add")!.click());
    expect(requestBody("/api/user/playlists")).toEqual({
      name: "Road Trip",
      track_ids: ["a", "b"],
    });
    expect(button("trackTable.createNewPlaylist")).toBeUndefined();

    delayedCreate = new Promise<Response>((resolve) => (finishCreate = resolve));
    const openCreateForm = async (value: string) => {
      await act(async () => button("trackTable.playlist")!.click());
      await act(async () => button("trackTable.createNewPlaylist")!.click());
      const input = container.querySelector<HTMLInputElement>(
        'input[placeholder="trackTable.playlistNamePlaceholder"]',
      )!;
      await act(async () => {
        Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(
          input,
          value,
        );
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      return input;
    };
    await openCreateForm("First");
    await act(async () => button("trackTable.add")!.click());
    await act(async () => button("trackTable.playlist")!.click());
    const draft = await openCreateForm("New draft");
    await act(async () =>
      finishCreate(Response.json({ id: "first", name: "First", track_ids: ["a", "b"] })),
    );
    expect(container.contains(draft)).toBe(true);
    expect(draft.value).toBe("New draft");
    expect(
      [...container.querySelectorAll("button")].some((item) => item.textContent?.includes("First")),
    ).toBe(true);
    await act(async () => button("trackTable.playlist")!.click());

    let finishQueue!: (ok: boolean) => void;
    addToQueue.mockReturnValueOnce(new Promise<boolean>((resolve) => (finishQueue = resolve)));
    delayedPlaylistLoad = new Promise<Response>((resolve) => (finishPlaylistLoad = resolve));
    await act(async () => button("trackTable.queue")!.click());
    await act(async () => button("trackTable.playlist")!.click());
    const loadsBeforeCancel = fetchMock.mock.calls.filter(
      ([url, opts]) => url === "/api/user/playlists" && opts?.method !== "POST",
    ).length;
    await act(async () => button("trackTable.playlist")!.click());
    expect(
      fetchMock.mock.calls.filter(
        ([url, opts]) => url === "/api/user/playlists" && opts?.method !== "POST",
      ),
    ).toHaveLength(loadsBeforeCancel);
    await act(async () => button("trackTable.selected")!.click());
    await act(async () => {
      finishQueue(false);
      finishPlaylistLoad(Response.json({ items: [{ id: "old", name: "Old playlist" }] }));
    });
    await act(async () => button("trackTable.select")!.click());
    await selectTrack("Track A");
    expect(button("Old playlist")).toBeUndefined();
    expect(container.textContent).not.toContain("trackTable.queueFailed");
  } finally {
    await act(async () => root.unmount());
    container.remove();
    usePlayer.setState({ addToQueue: originalAddToQueue });
    clearLoginSession();
    localStorage.removeItem("token");
    vi.unstubAllGlobals();
  }
});
