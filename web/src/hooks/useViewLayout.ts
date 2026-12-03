import { useState } from "react";

export function useViewLayout(page: "albums" | "artists") {
  const key = `sonicore_view_layout_${page}`;
  const [layout, setLayout] = useState<"grid" | "list">(() => {
    try {
      if (localStorage.getItem(key) === "list") return "list";
    } catch {}
    return "grid";
  });

  function toggleLayout() {
    const nextLayout = layout === "grid" ? "list" : "grid";
    setLayout(nextLayout);
    try {
      localStorage.setItem(key, nextLayout);
    } catch {}
  }

  return { layout, toggleLayout };
}
