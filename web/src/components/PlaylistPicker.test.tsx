import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api } from "../api/client";
import { usePlaylists, type Playlist } from "../stores/playlists";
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
  await changePlaylistName(name, "Road Trip");
  return name;
}

async function changePlaylistName(name: HTMLInputElement, value: string) {
  await act(async () => {
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    setValue.call(name, value);
    name.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

it("sends all tracks at once and only publishes the playlist after success", async () => {
  const tracks = Array.from({ length: 501 }, (_, index) => `t-${index}`);
  let finish!: (playlist: Playlist) => void;
  const create = vi
    .spyOn(api.user, "createPlaylist")
    .mockReturnValue(new Promise((resolve) => (finish = resolve)));
  const onCreated = vi.fn();
  await act(async () => {
    root.render(
      <PlaylistPicker items={[]} trackIds={tracks} onAdd={vi.fn()} onCreated={onCreated} />,
    );
  });
  await enterPlaylistName();
  await act(async () => button("trackTable.add").click());
  expect(create).toHaveBeenCalledExactlyOnceWith("Road Trip", tracks);
  expect(usePlaylists.getState().list).toEqual([]);
  expect(onCreated).not.toHaveBeenCalled();

  await act(async () => finish({ id: "pl-1", name: "Road Trip", track_ids: tracks }));
  expect(onCreated).toHaveBeenCalledWith(
    expect.objectContaining({ id: "pl-1", track_ids: tracks }),
  );
  expect(document.activeElement).toBe(button("trackTable.createNewPlaylist"));
});

it.each([
  { items: [], currentPlaylistName: "Road Trip", message: "playlist.tracksAlreadyInSameName" },
  { items: [], message: "playlist.nameExists" },
  {
    items: [{ id: "pl-1", name: "Road Trip", has: false }],
    message: "playlist.nameExistsInPicker",
  },
])("shows $message for a duplicate name", async ({ items, currentPlaylistName, message }) => {
  vi.spyOn(api.user, "createPlaylist").mockRejectedValue(
    Object.assign(new Error("duplicate name"), { code: 315 }),
  );
  vi.spyOn(api.user, "playlists").mockResolvedValue({ items: [] });
  await act(async () => {
    root.render(
      <PlaylistPicker
        items={items}
        currentPlaylistName={currentPlaylistName}
        trackIds={["t-1"]}
        onAdd={vi.fn()}
        onCreated={vi.fn()}
      />,
    );
  });
  await enterPlaylistName();
  await act(async () => button("trackTable.add").click());
  expect(container.querySelector('[role="alert"]')?.textContent).toBe(message);
});

it("recovers from an empty create response and returns focus on cancel", async () => {
  vi.spyOn(api.user, "createPlaylist").mockResolvedValue(null);
  vi.spyOn(api.user, "playlists").mockResolvedValue({ items: [] });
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
