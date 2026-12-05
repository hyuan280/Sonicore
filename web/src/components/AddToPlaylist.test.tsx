import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api } from "../api/client";
import { usePlaylists } from "../stores/playlists";
import { AddBtn } from "./AddToPlaylist";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));

let container: HTMLDivElement;
let root: Root;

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

const button = (text: string) =>
  [...container.querySelectorAll("button")].find(
    (element) => element.textContent?.trim() === text,
  )!;

it("keeps the reopened list's membership when an earlier creation returns the same playlist", async () => {
  vi.spyOn(api.user, "playlists")
    .mockResolvedValueOnce({ items: [] })
    .mockResolvedValueOnce({ items: [{ id: "pl-1", name: "Mix", track_ids: [] }] });
  let finishCreate!: (result: { id: string; name: string; track_ids: string[] }) => void;
  vi.spyOn(api.user, "createPlaylist").mockReturnValue(
    new Promise((resolve) => (finishCreate = resolve)),
  );
  const onDone = vi.fn();
  await act(async () => root.render(<AddBtn trackId="track-1" onDone={onDone} />));
  const trigger = container.querySelector<HTMLButtonElement>(
    'button[title="trackTable.addToPlaylist"]',
  )!;
  await act(async () => trigger.click());
  await act(async () => button("trackTable.createNewPlaylist").click());
  const input = container.querySelector("input")!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "Mix");
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await act(async () => button("trackTable.add").click());
  await act(async () => trigger.click());
  await act(async () => trigger.click());
  expect(button("Mix").disabled).toBe(false);

  await act(async () => finishCreate({ id: "pl-1", name: "Mix", track_ids: ["track-1"] }));
  expect(onDone).toHaveBeenCalledOnce();
  expect(container.textContent?.match(/Mix/g)).toHaveLength(1);
  expect(button("Mix").disabled).toBe(false);
});

it("opens above the trigger and limits height to the scroll container and player bar", async () => {
  vi.stubGlobal("innerHeight", 768);
  vi.spyOn(api.user, "playlists").mockResolvedValue({ items: [] });
  await act(async () => {
    root.render(
      <>
        <main style={{ overflowY: "auto" }}>
          <AddBtn trackId="track-1" />
        </main>
        <div data-player-bar />
      </>,
    );
  });
  const main = container.querySelector("main")!;
  const trigger = main.querySelector("button")!;
  Object.defineProperty(main, "clientHeight", { value: 400 });
  vi.spyOn(main, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 320, 600, 400));
  vi.spyOn(trigger.parentElement!, "getBoundingClientRect").mockReturnValue(
    new DOMRect(200, 504, 24, 24),
  );
  vi.spyOn(
    container.querySelector<HTMLElement>("[data-player-bar]")!,
    "getBoundingClientRect",
  ).mockReturnValue(new DOMRect(0, 704, 600, 64));
  await act(async () => trigger.click());
  const panel = trigger.parentElement!.querySelector<HTMLElement>(".absolute")!;
  expect(panel.classList.contains("bottom-full")).toBe(true);
  expect(panel.style.maxHeight).toBe("180px");
});

it.each([true, false])(
  "preserves a confirmed add across reopening (GET finishes first: %s)",
  async (getFirst) => {
    const snapshot = { items: [{ id: "pl-1", name: "Mix", track_ids: [] }] };
    let finishLoad!: (value: typeof snapshot) => void;
    let finishAdd!: () => void;
    vi.spyOn(api.user, "playlists")
      .mockResolvedValueOnce(snapshot)
      .mockReturnValueOnce(new Promise((resolve) => (finishLoad = resolve)));
    vi.spyOn(api.user, "addTracksToPlaylist").mockReturnValue(
      new Promise<void>((resolve) => (finishAdd = resolve)),
    );
    await act(async () => root.render(<AddBtn trackId="track-1" />));
    const trigger = container.querySelector<HTMLButtonElement>(
      'button[title="trackTable.addToPlaylist"]',
    )!;
    await act(async () => trigger.click());
    await act(async () => button("Mix").click());
    await act(async () => trigger.click());
    await act(async () => trigger.click());
    if (getFirst) await act(async () => finishLoad(snapshot));
    await act(async () => finishAdd());
    if (!getFirst) await act(async () => finishLoad(snapshot));
    expect(button("MixtrackTable.added").disabled).toBe(true);
  },
);
