import { useLayoutEffect, useState, type RefObject } from "react";

const PANEL_HEIGHT = 208;
const PANEL_WIDTH = 256;
const GAP = 4;

export function usePlaylistPanel(
  anchorRef: RefObject<HTMLElement | null>,
  open: boolean,
  centered = false,
) {
  const [flipUp, setFlipUp] = useState(false);
  const [style, setStyle] = useState({ left: 0, width: PANEL_WIDTH, maxHeight: 0 });

  useLayoutEffect(() => {
    const anchor = anchorRef.current;
    if (!open || !anchor) return;
    const playerBar = document.querySelector<HTMLElement>("[data-player-bar]");
    const clippingParents: { element: HTMLElement; x: boolean; y: boolean }[] = [];
    const clips = /^(auto|scroll|hidden|clip|overlay)$/;
    for (let parent = anchor.parentElement; parent; parent = parent.parentElement) {
      const css = getComputedStyle(parent);
      const x = clips.test(css.overflowX || css.overflowY) || parent.tagName === "MAIN";
      const y = clips.test(css.overflowY);
      if (x || y) clippingParents.push({ element: parent, x, y });
    }
    const viewport = window.visualViewport;
    const reposition = () => {
      let top = viewport?.offsetTop ?? 0;
      let bottom = top + (viewport?.height ?? window.innerHeight);
      let left = viewport?.offsetLeft ?? 0;
      let right = left + (viewport?.width ?? window.innerWidth);
      const bar = playerBar?.getBoundingClientRect();
      if (bar && bar.height > 0) bottom = Math.min(bottom, bar.top);
      for (const { element, x, y } of clippingParents) {
        const rect = element.getBoundingClientRect();
        if (x && element.clientWidth > 0) {
          const innerLeft = rect.left + element.clientLeft;
          left = Math.max(left, innerLeft);
          right = Math.min(right, innerLeft + element.clientWidth);
        }
        if (y) {
          const innerTop = rect.top + element.clientTop;
          top = Math.max(top, innerTop);
          bottom = Math.min(bottom, innerTop + element.clientHeight);
        }
      }
      const rect = anchor.getBoundingClientRect();
      const above = rect.top - GAP - top;
      const below = bottom - rect.bottom - GAP;
      const up = below < PANEL_HEIGHT && above > below;
      const maxHeight =
        rect.bottom > top && rect.top < bottom
          ? Math.max(0, Math.min(PANEL_HEIGHT, up ? above : below))
          : 0;
      left += 8;
      right -= 8;
      const width = Math.max(0, Math.min(PANEL_WIDTH, right - left));
      const preferred = centered ? rect.left + (rect.width - width) / 2 : rect.left;
      const offset = Math.max(left, Math.min(preferred, right - width)) - rect.left;
      setFlipUp(up);
      setStyle((previous) =>
        previous.left === offset && previous.width === width && previous.maxHeight === maxHeight
          ? previous
          : { left: offset, width, maxHeight },
      );
    };
    reposition();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(reposition);
    for (const element of [anchor, ...clippingParents.map(({ element }) => element), playerBar]) {
      if (element) observer?.observe(element);
    }
    window.addEventListener("scroll", reposition, true);
    window.addEventListener("resize", reposition);
    viewport?.addEventListener("resize", reposition);
    viewport?.addEventListener("scroll", reposition);
    return () => {
      observer?.disconnect();
      window.removeEventListener("scroll", reposition, true);
      window.removeEventListener("resize", reposition);
      viewport?.removeEventListener("resize", reposition);
      viewport?.removeEventListener("scroll", reposition);
    };
  }, [anchorRef, open, centered]);

  const scrollPanel = style.maxHeight < 150 || style.width < 200;
  return {
    scrollPanel,
    positionClass: flipUp ? "bottom-full" : "top-full",
    style: {
      ...style,
      visibility: style.maxHeight && style.width ? undefined : ("hidden" as const),
      [flipUp ? "marginBottom" : "marginTop"]: GAP,
    },
  };
}
