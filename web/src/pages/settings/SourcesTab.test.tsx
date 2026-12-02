import { createInstance } from "i18next";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { I18nextProvider } from "react-i18next";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import en from "../../i18n/locales/en/translation.json";
import zh from "../../i18n/locales/zh/translation.json";
import SourcesTab from "./SourcesTab";

const testPath = "/api/admin/settings/source/netease/test";
const settingsPath = "/api/admin/settings/source";
const cookie = "MUSIC_U=test-session; __csrf=token";

describe("SourcesTab NetEase settings", () => {
  let container: HTMLDivElement;
  let root: Root | undefined;
  const fetchMock = vi.fn<typeof fetch>();
  const i18n = createInstance();

  function requests(path: string, method: string) {
    return fetchMock.mock.calls.filter(([url, opts]) => url === path && opts?.method === method);
  }

  async function editCookie(value: string) {
    const input = container.querySelector<HTMLInputElement>('input[type="password"]')!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(input, value);
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
  }

  async function save() {
    const button = [...container.querySelectorAll("button")].find(
      (item) => item.textContent === en.admin.save,
    );
    expect(button).toBeDefined();
    await act(async () => button!.click());
  }

  beforeEach(async () => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    fetchMock.mockReset().mockImplementation(async () => Response.json({ source: {} }));
    vi.stubGlobal("fetch", fetchMock);
    await i18n.init({ lng: "en", resources: { en: { translation: en }, zh: { translation: zh } } });
    container = document.createElement("div");
    document.body.append(container);
    root = createRoot(container);
    await act(async () => {
      root!.render(
        <I18nextProvider i18n={i18n}>
          <SourcesTab />
        </I18nextProvider>,
      );
    });
  });

  afterEach(async () => {
    await act(async () => root?.unmount());
    root = undefined;
    container.remove();
    vi.unstubAllGlobals();
  });

  it.each([
    { status: 422, body: { status: "not_logged_in" }, key: "neteaseCookieTestNotLoggedIn" },
    { status: 400, body: { code: 4 }, key: "neteaseCookieTestInvalidBody" },
    { status: 502, body: {}, key: "neteaseCookieTestFailed" },
  ] as const)("localizes a $status error without saving", async ({ status, body, key }) => {
    fetchMock.mockResolvedValueOnce(Response.json(body, { status }));
    await editCookie(cookie);
    await save();
    expect(requests(testPath, "POST")).toHaveLength(1);
    expect(requests(settingsPath, "PUT")).toHaveLength(0);
    expect(container.textContent).toContain(en.admin[key]);
    await act(async () => {
      await i18n.changeLanguage("zh");
    });
    expect(container.textContent).toContain(zh.admin[key]);
  });

  it("saves only the validated cookie", async () => {
    fetchMock.mockResolvedValueOnce(Response.json({ status: "ok" }));
    await editCookie(` ${cookie} `);
    await save();
    const validation = requests(testPath, "POST");
    const writes = requests(settingsPath, "PUT");
    expect(validation).toHaveLength(1);
    expect(writes).toHaveLength(1);
    expect(fetchMock.mock.calls.indexOf(validation[0])).toBeLessThan(
      fetchMock.mock.calls.indexOf(writes[0]),
    );
    expect(JSON.parse(validation[0][1]!.body as string)).toEqual({ cookie });
    expect(JSON.parse(writes[0][1]!.body as string).source.netease.cookie).toBe(cookie);
  });

  it("skips validation when no new cookie is entered", async () => {
    const toggle = [...container.querySelectorAll<HTMLButtonElement>('[role="switch"]')].find(
      (item) => item.getAttribute("aria-label") === en.admin.enableNetease,
    );
    expect(toggle).toBeDefined();
    await act(async () => toggle!.click());
    await save();
    expect(requests(testPath, "POST")).toHaveLength(0);
    const writes = requests(settingsPath, "PUT");
    expect(writes).toHaveLength(1);
    expect(JSON.parse(writes[0][1]!.body as string).source.netease).not.toHaveProperty("cookie");
  });

  it("uses the current language when validation finishes after a language switch", async () => {
    let resolveResponse!: (response: Response) => void;
    fetchMock.mockReturnValueOnce(
      new Promise<Response>((resolve) => {
        resolveResponse = resolve;
      }),
    );
    await editCookie(cookie);
    await save();
    await act(async () => {
      await i18n.changeLanguage("zh");
    });
    await act(async () => {
      resolveResponse(Response.json({ status: "rate_limited" }, { status: 429 }));
    });
    expect(container.textContent).toContain(zh.admin.neteaseCookieTestRateLimited);
    expect(requests(settingsPath, "PUT")).toHaveLength(0);
  });

  it("aborts validation on unmount and ignores a late success", async () => {
    let resolveResponse!: (response: Response) => void;
    const pending = new Promise<Response>((resolve) => {
      resolveResponse = resolve;
    });
    fetchMock.mockReturnValueOnce(pending);
    await editCookie(cookie);
    await save();
    const signal = requests(testPath, "POST")[0][1]?.signal;
    expect(signal?.aborted).toBe(false);
    await act(async () => root!.unmount());
    root = undefined;
    expect(signal?.aborted).toBe(true);
    await act(async () => resolveResponse(Response.json({ status: "ok" })));
    expect(requests(settingsPath, "PUT")).toHaveLength(0);
  });
});
