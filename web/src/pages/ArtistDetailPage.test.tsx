import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { MemoryRouter, Route, Routes } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { api } from "../api/client";
import { ERROR_CODES } from "../i18n/errorCodes";
import { usePlayer, type PlayerTrack } from "../stores/player";
import ArtistDetailPage from "./ArtistDetailPage";

vi.mock("react-i18next", () => ({ useTranslation: () => ({ t: (key: string) => key }) }));
vi.mock("../components/TrackTable", () => ({
  default: ({ header }: { header: React.ReactNode }) => header,
}));
vi.mock("../api/client", () => ({
  api: {
    data: { artist: vi.fn(), artistQueue: vi.fn(), lyrics: vi.fn() },
    user: { saveQueue: vi.fn(), updateSettings: vi.fn() },
  },
}));

const song = (id: string): PlayerTrack => ({ id, title: id, duration: 120, suffix: "mp3" });
let container: HTMLDivElement;
let root: Root;
let returnQueue: (result: { tracks: PlayerTrack[] }) => void;
let rejectQueue: (error: unknown) => void;

beforeEach(async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.clearAllMocks();
  usePlayer.setState(usePlayer.getInitialState());
  vi.mocked(api.data.artist).mockResolvedValue({
    artist: { name: "Artist", country: "" },
    tracks: [],
    total: 1,
  });
  vi.mocked(api.data.artistQueue).mockReturnValue(
    new Promise((resolve, reject) => {
      returnQueue = resolve;
      rejectQueue = reject;
    }),
  );
  vi.mocked(api.data.lyrics).mockResolvedValue({ lyrics: "" });
  vi.mocked(api.user.saveQueue).mockResolvedValue(null);
  vi.mocked(api.user.updateSettings).mockResolvedValue(null);
  usePlayer.getState().setQueue([song("current"), song("next")]);
  container = document.createElement("div");
  root = createRoot(container);
  await act(async () => {
    root.render(
      <MemoryRouter initialEntries={["/artists/artist"]}>
        <Routes>
          <Route path="/artists/:artistId" element={<ArtistDetailPage />} />
        </Routes>
      </MemoryRouter>,
    );
  });
  const playAll = [...container.querySelectorAll("button")].find(
    (button) => button.textContent === "player.playAll",
  );
  expect(playAll).toBeDefined();
  await act(async () => playAll!.click());
});

afterEach(async () => {
  await act(async () => root.unmount());
  vi.unstubAllGlobals();
});

it("does not restore the queue when the response arrives after clearQueue", async () => {
  await act(async () => usePlayer.getState().clearQueue());
  await act(async () => returnQueue({ tracks: [song("artist-track")] }));
  expect(usePlayer.getState().queue).toEqual([]);
  expect(usePlayer.getState().playing).toBe(false);
});

it("applies the requested queue after the current track advances naturally", async () => {
  await act(async () => usePlayer.getState().advanceTrack());
  expect(usePlayer.getState().track?.id).toBe("next");
  await act(async () => returnQueue({ tracks: [song("artist-track")] }));
  expect(usePlayer.getState().track?.id).toBe("artist-track");
});

it("refreshes the detail and disables play all when no playable tracks remain", async () => {
  vi.mocked(api.data.artist).mockResolvedValueOnce({
    artist: { name: "Artist", country: "" },
    tracks: [],
    total: 0,
  });
  await act(async () => rejectQueue({ code: ERROR_CODES.NO_PLAYABLE_TRACKS, status: 404 }));
  expect(api.data.artist).toHaveBeenCalledTimes(2);
  expect(container.querySelector('[role="status"]')?.textContent).toBe(
    "errors.common.NO_PLAYABLE_TRACKS",
  );
  expect(container.querySelector("button")?.disabled).toBe(true);
  expect(usePlayer.getState().track?.id).toBe("current");
});
