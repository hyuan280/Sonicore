import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api } from "../api/client";
import { PLAYLIST_CREATION_BATCH_SIZE, usePlaylists } from "../stores/playlists";
import { PlaylistPicker } from "./PlaylistPicker";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));

let container: HTMLDivElement;
let root: ReturnType<typeof createRoot>;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  usePlaylists.setState({ list: [] });
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

const button = (label: string) =>
  [...container.querySelectorAll("button")].find((item) => item.textContent?.trim() === label)!;

async function enterPlaylistName() {
  await act(async () => button("trackTable.createNewPlaylist").click());
  const name = container.querySelector("input")!;
  await act(async () => {
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    setValue.call(name, "Road Trip");
    name.dispatchEvent(new Event("input", { bubbles: true }));
  });
  return name;
}

it("retries a failed overflow batch without creating another playlist", async () => {
  const create = vi.spyOn(api.user, "createPlaylist").mockResolvedValue({ id: "pl-1" });
  const append = vi
    .spyOn(api.user, "addPlaylistCreationTracks")
    .mockRejectedValueOnce(new Error("batch failed"))
    .mockResolvedValue({ id: "pl-1" });
  const trackIds = Array.from({ length: PLAYLIST_CREATION_BATCH_SIZE + 1 }, (_, i) => `t-${i}`);
  const onCreated = vi.fn();
  await act(async () => {
    root.render(
      <PlaylistPicker items={[]} trackIds={trackIds} onAdd={vi.fn()} onCreated={onCreated} />,
    );
  });
  await enterPlaylistName();
  await act(async () => button("trackTable.add").click());
  expect(create).toHaveBeenCalledWith("Road Trip", trackIds.slice(0, -1));
  expect(append).toHaveBeenCalledWith("pl-1", trackIds.slice(-1));
  expect(container.querySelector('[role="alert"]')?.textContent).toBe(
    "trackTable.createPlaylistBatchFailed",
  );
  expect(onCreated).not.toHaveBeenCalled();

  await act(async () => button("trackTable.add").click());
  expect(create).toHaveBeenCalledTimes(1);
  expect(append).toHaveBeenCalledTimes(2);
  expect(append).toHaveBeenLastCalledWith("pl-1", trackIds.slice(-1));
  expect(onCreated).toHaveBeenCalledWith(
    expect.objectContaining({ id: "pl-1", track_ids: trackIds }),
  );
  expect(document.activeElement).toBe(button("trackTable.createNewPlaylist"));
});

it("recovers from an empty create response and returns focus on cancel", async () => {
  vi.spyOn(api.user, "createPlaylist").mockResolvedValue(null);
  await act(async () => {
    root.render(
      <PlaylistPicker menu items={[]} trackIds={["t-1"]} onAdd={vi.fn()} onCreated={vi.fn()} />,
    );
  });
  const name = await enterPlaylistName();
  await act(async () => button("trackTable.add").click());
  expect(container.querySelector('[role="alert"]')?.textContent).toBe(
    "trackTable.createNewPlaylistFailed",
  );
  expect(name.value).toBe("Road Trip");
  expect(name.readOnly).toBe(false);
  expect(button("trackTable.add").disabled).toBe(false);

  const cancel = button("playlist.cancel");
  expect(cancel.disabled).toBe(false);
  await act(async () => {
    cancel.focus();
    cancel.click();
  });
  expect(document.activeElement).toBe(button("trackTable.createNewPlaylist"));
});

it("disables all playlist actions until an existing-playlist request finishes", async () => {
  let finish!: () => void;
  const onAdd = vi.fn(() => new Promise<void>((resolve) => (finish = resolve)));
  await act(async () => {
    root.render(
      <PlaylistPicker
        items={[
          { id: "pl-1", name: "Road Trip", has: false },
          { id: "pl-2", name: "Mix", has: false },
        ]}
        trackIds={["t-1"]}
        onAdd={onAdd}
        onCreated={vi.fn()}
      />,
    );
  });
  await act(async () => button("Road Trip").click());
  expect(onAdd).toHaveBeenCalledWith("pl-1");
  expect(button("Road Trip").disabled).toBe(true);
  expect(button("Mix").disabled).toBe(true);
  expect(button("trackTable.createNewPlaylist").disabled).toBe(true);

  await act(async () => finish());
  expect(button("Road Trip").disabled).toBe(false);
  expect(button("Mix").disabled).toBe(false);
  expect(button("trackTable.createNewPlaylist").disabled).toBe(false);
});
