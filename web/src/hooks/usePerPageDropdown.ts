import { useEffect, useRef, useState } from "react";

export function usePerPageDropdown() {
  const [perPageOpen, setPerPageOpen] = useState(false);
  const perPageRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!perPageOpen) return;

    const closeOnOutsideClick = (event: PointerEvent) => {
      const dropdown = perPageRef.current;
      if (dropdown && event.target instanceof Node && !dropdown.contains(event.target)) {
        setPerPageOpen(false);
      }
    };
    document.addEventListener("pointerdown", closeOnOutsideClick, true);
    return () => document.removeEventListener("pointerdown", closeOnOutsideClick, true);
  }, [perPageOpen]);

  return { perPageOpen, setPerPageOpen, perPageRef };
}
