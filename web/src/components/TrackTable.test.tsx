import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { beginLoginSession, clearLoginSession } from "../api/loginSession";
import TrackTable from "./TrackTable";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("./TrackContextMenu", () => ({ default: () => <div role="menu" /> }));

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
