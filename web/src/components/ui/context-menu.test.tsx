import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { ContextMenu, ContextMenuItem } from "./context-menu";

it("keeps the submenu inside the viewport when neither side has enough room", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("innerWidth", 600);
  vi.stubGlobal("innerHeight", 320);
  const viewport = Object.assign(new EventTarget(), {
    offsetTop: 0,
    offsetLeft: 0,
    width: 600,
    height: 320,
  });
  vi.stubGlobal("visualViewport", viewport);
  const onClose = vi.fn();
  vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement,
  ) {
    if (this.matches('[role="menu"]')) {
      if (this.textContent === "Playlists") return new DOMRect(0, 0, 256, 208);
      return new DOMRect(220, 128, 176, 36);
    }
    return new DOMRect(220, 128, 176, 36);
  });
  const container = document.createElement("div");
  const root = createRoot(container);
  try {
    await act(async () => {
      root.render(
        <ContextMenu x={220} y={128} onClose={onClose}>
          <ContextMenuItem submenu={<div>Playlists</div>}>Add to playlist</ContextMenuItem>
        </ContextMenu>,
      );
    });
    await act(async () => document.querySelector<HTMLButtonElement>('[role="menuitem"]')!.click());
    const submenu = [...document.querySelectorAll<HTMLElement>('[role="menu"]')].find(
      (menu) => menu.textContent === "Playlists",
    )!;
    // Stack the submenu below the trigger without covering it.
    expect(submenu.parentElement?.style.left).toBe("0px");
    expect(submenu.style.width).toBe("256px");
    expect(submenu.parentElement?.style.top).toBe("36px");
    expect(submenu.style.maxHeight).toBe("min(13rem, 148px)");
    await act(async () => {
      viewport.height = 100;
      viewport.dispatchEvent(new Event("resize"));
    });
    expect(submenu.style.maxHeight).toBe("min(13rem, 84px)");
    expect(submenu.parentElement?.style.top).toBe("-120px");
    expect(onClose).not.toHaveBeenCalled();

    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", isComposing: true }));
    });
    expect(onClose).not.toHaveBeenCalled();
    await act(async () => {
      document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }));
      window.dispatchEvent(new Event("resize"));
    });
    expect(onClose).toHaveBeenCalledTimes(2);
  } finally {
    await act(async () => root.unmount());
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  }
});
