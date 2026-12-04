import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { ChevronRight } from "lucide-react";
import { cn } from "../../lib/utils";
import { MenuContext, MenuItem } from "./menu";

// ContextMenu renders a pointer-driven right-click menu through a portal with
// fixed positioning. The panel is clamped to the viewport and closes on
// outside mousedown, Escape, scroll or resize. Keyboard-only operation is not
// supported (the menu can only be triggered by a contextmenu event), so there
// is deliberately no focus handling. Items may expose a hover/click submenu
// that flips to the left/up when there is no room on the right/below.

const VIEWPORT_MARGIN = 8;
const SUBMENU_PANEL_WIDTH = 256;
const SUBMENU_GAP = 4;

export function ContextMenu({
  x,
  y,
  onClose,
  error,
  children,
}: {
  x: number;
  y: number;
  onClose: () => void;
  error?: string;
  children: React.ReactNode;
}) {
  const panelRef = useRef<HTMLDivElement>(null);
  const errorRef = useRef<HTMLDivElement>(null);
  const [offset, setOffset] = useState({ dx: 0, dy: 0 });
  const [errorAbove, setErrorAbove] = useState(false);

  useLayoutEffect(() => {
    const el = panelRef.current;
    if (!el) return;
    const rect = el.getBoundingClientRect();
    let dx = 0;
    let dy = 0;
    if (x + rect.width + VIEWPORT_MARGIN > window.innerWidth) {
      dx = Math.max(VIEWPORT_MARGIN, window.innerWidth - rect.width - VIEWPORT_MARGIN) - x;
    }
    if (y + rect.height + VIEWPORT_MARGIN > window.innerHeight) {
      dy = Math.max(VIEWPORT_MARGIN, window.innerHeight - rect.height - VIEWPORT_MARGIN) - y;
    }
    setOffset({ dx, dy });
  }, [x, y]);

  // The error bubble is absolutely positioned so it never grows the panel (the
  // items must not shift under the cursor). Flip it above the panel when there
  // is no room below.
  useLayoutEffect(() => {
    if (!error) return;
    const panel = panelRef.current;
    const el = errorRef.current;
    if (!panel || !el) return;
    const panelRect = panel.getBoundingClientRect();
    const h = el.getBoundingClientRect().height;
    setErrorAbove(panelRect.bottom + 4 + h + VIEWPORT_MARGIN > window.innerHeight);
  }, [error]);

  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      if (panelRef.current?.contains(e.target as Node)) return;
      onClose();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !e.isComposing) onClose();
    };
    // Ignore scrolls that happen inside the panel (e.g. the playlist submenu
    // list); only viewport/ancestor scrolls should dismiss the menu.
    const onViewport = (e: Event) => {
      if (e.target instanceof Node && panelRef.current?.contains(e.target)) return;
      onClose();
    };
    document.addEventListener("mousedown", onDown, true);
    document.addEventListener("keydown", onKey);
    window.addEventListener("scroll", onViewport, true);
    window.addEventListener("resize", onViewport);
    return () => {
      document.removeEventListener("mousedown", onDown, true);
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("scroll", onViewport, true);
      window.removeEventListener("resize", onViewport);
    };
  }, [onClose]);

  return createPortal(
    <div
      ref={panelRef}
      role="menu"
      style={{ top: y + offset.dy, left: x + offset.dx }}
      onContextMenu={(e) => {
        if (!(e.target instanceof HTMLInputElement)) e.preventDefault();
      }}
      className="fixed z-[70] min-w-44 bg-zinc-800 border border-zinc-700 rounded-lg shadow-xl py-1"
    >
      <MenuContext.Provider value={{ close: onClose }}>{children}</MenuContext.Provider>
      {error && (
        <div
          ref={errorRef}
          role="status"
          className={cn(
            "absolute left-0 right-0 px-3 py-2 text-xs text-red-400 bg-zinc-800 border border-zinc-700 rounded-lg shadow-xl",
            errorAbove ? "bottom-full mb-1" : "top-full mt-1",
          )}
        >
          {error}
        </div>
      )}
    </div>,
    document.body,
  );
}

// ContextMenuItem renders a simple MenuItem, or a submenu-opening item when
// `submenu` is given. The submenu opens on hover or click (so it is reachable
// with touch as well) and closes when the pointer leaves. It flips left/up
// when it would overflow the viewport.
export function ContextMenuItem({
  icon,
  onClick,
  danger,
  disabled,
  submenu,
  onHover,
  children,
}: {
  icon?: React.ReactNode;
  onClick?: () => boolean | void | Promise<boolean | void>;
  danger?: boolean;
  disabled?: boolean;
  submenu?: React.ReactNode;
  // Called when the pointer moves onto this item (a real focus switch).
  onHover?: () => void;
  children: React.ReactNode;
}) {
  const [subOpen, setSubOpen] = useState(false);
  const [placement, setPlacement] = useState<{
    left: number;
    width: number;
    bridgeLeft: number;
    bridgeRight: number;
    maxHeight: number;
    top?: number;
    bottom?: number;
  }>();
  const anchorRef = useRef<HTMLDivElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);

  useLayoutEffect(() => {
    if (!submenu || !subOpen) return;
    const el = panelRef.current;
    const anchor = anchorRef.current;
    if (!el || !anchor) return;
    const viewport = window.visualViewport;
    const reposition = () => {
      const a = anchor.getBoundingClientRect();
      const leftEdge = (viewport?.offsetLeft ?? 0) + VIEWPORT_MARGIN;
      const rightEdge = leftEdge + (viewport?.width ?? window.innerWidth) - 2 * VIEWPORT_MARGIN;
      const topEdge = (viewport?.offsetTop ?? 0) + VIEWPORT_MARGIN;
      const bottomEdge = topEdge + (viewport?.height ?? window.innerHeight) - 2 * VIEWPORT_MARGIN;
      const width = Math.min(SUBMENU_PANEL_WIDTH, Math.max(0, rightEdge - leftEdge));
      const spaceRight = rightEdge - a.right - SUBMENU_GAP;
      const spaceLeft = a.left - leftEdge - SUBMENU_GAP;
      const stacked = spaceRight < width && spaceLeft < width;
      const preferredLeft = stacked
        ? a.left
        : spaceRight >= width
          ? a.right + SUBMENU_GAP
          : a.left - SUBMENU_GAP - width;
      const panelLeft = Math.max(leftEdge, Math.min(preferredLeft, rightEdge - width));
      const bridgeLeft = Math.max(0, panelLeft - a.right);
      const bridgeRight = Math.max(0, a.left - panelLeft - width);
      const downStart = Math.max(topEdge, stacked ? a.bottom : a.top);
      const upEnd = Math.min(bottomEdge, stacked ? a.top : a.bottom);
      const spaceDown = bottomEdge - downStart;
      const spaceUp = upEnd - topEdge;
      const height = el.getBoundingClientRect().height;
      const flipY = height > spaceDown && spaceUp > spaceDown;
      // If the keyboard covers the entire trigger, keep its open submenu reachable.
      const beyondViewport = a.top >= bottomEdge || a.bottom <= topEdge;
      const availableHeight = beyondViewport ? bottomEdge - topEdge : flipY ? spaceUp : spaceDown;
      setPlacement({
        left: panelLeft - a.left - bridgeLeft,
        width,
        bridgeLeft,
        bridgeRight,
        maxHeight: Math.max(0, availableHeight),
        top: beyondViewport ? topEdge - a.top : flipY ? undefined : downStart - a.top,
        bottom: !beyondViewport && flipY ? a.bottom - upEnd : undefined,
      });
    };
    reposition();
    const observer =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(reposition);
    observer?.observe(el);
    observer?.observe(anchor);
    viewport?.addEventListener("resize", reposition);
    viewport?.addEventListener("scroll", reposition);
    return () => {
      observer?.disconnect();
      viewport?.removeEventListener("resize", reposition);
      viewport?.removeEventListener("scroll", reposition);
    };
  }, [submenu, subOpen]);

  if (!submenu) {
    return (
      <MenuItem
        icon={icon}
        danger={danger}
        disabled={disabled}
        onClick={onClick}
        onMouseEnter={onHover}
      >
        {children}
      </MenuItem>
    );
  }

  return (
    <div
      ref={anchorRef}
      className="relative"
      onMouseEnter={() => {
        if (disabled) return;
        onHover?.();
        setSubOpen(true);
      }}
      onMouseLeave={() => {
        if (!panelRef.current?.contains(document.activeElement)) setSubOpen(false);
      }}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget) && !e.currentTarget.matches(":hover")) {
          setSubOpen(false);
        }
      }}
    >
      <button
        type="button"
        role="menuitem"
        aria-haspopup="menu"
        aria-expanded={subOpen}
        disabled={disabled}
        onClick={async (e) => {
          e.stopPropagation();
          try {
            await onClick?.();
          } catch (err) {
            console.warn("[context-menu] menu item action failed", err);
          }
          setSubOpen(true);
        }}
        className={cn(
          "w-full text-left px-3 py-2 text-sm cursor-pointer flex items-center gap-2 disabled:opacity-50 disabled:cursor-not-allowed",
          danger ? "text-red-400 hover:text-red-300" : "text-zinc-300 hover:text-white",
          "hover:bg-zinc-700/60",
        )}
      >
        {icon && <span className="shrink-0">{icon}</span>}
        <span className="flex-1 truncate">{children}</span>
        <ChevronRight className="w-3.5 h-3.5 shrink-0 opacity-60" />
      </button>
      {subOpen && (
        <div
          className="absolute z-10 w-max"
          style={{
            left: placement?.left,
            top: placement?.top,
            bottom: placement?.bottom,
            paddingLeft: placement?.bridgeLeft,
            paddingRight: placement?.bridgeRight,
          }}
        >
          <div
            ref={panelRef}
            role="menu"
            style={{
              width: placement?.width ?? SUBMENU_PANEL_WIDTH,
              maxHeight: placement && `min(13rem, ${placement.maxHeight}px)`,
            }}
            className={cn(
              "flex max-h-52 flex-col overflow-y-auto rounded-lg border border-zinc-700 bg-zinc-800 shadow-xl",
              placement &&
                (placement.maxHeight < 150 || placement.width < 200) &&
                "[&>*]:shrink-0 [&>*]:overflow-visible",
            )}
            onClick={(e) => e.stopPropagation()}
          >
            {submenu}
          </div>
        </div>
      )}
    </div>
  );
}
