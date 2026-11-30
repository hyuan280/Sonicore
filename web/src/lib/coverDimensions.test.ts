import { describe, expect, it } from "vitest";
import { coverDimensions } from "./coverDimensions";

describe("coverDimensions", () => {
  it("reads PNG dimensions without decoding oversized pixel data", () => {
    const buffer = new ArrayBuffer(24);
    new Uint8Array(buffer).set([137, 80, 78, 71, 13, 10, 26, 10, 0, 0, 0, 13, 73, 72, 68, 82]);
    const view = new DataView(buffer);
    view.setUint32(16, 65536);
    view.setUint32(20, 65536);
    expect(coverDimensions(buffer)).toEqual([65536, 65536]);
  });

  it("skips JPEG metadata and reads a progressive frame header", () => {
    const bytes = Uint8Array.of(
      0xff,
      0xd8,
      0xff,
      0xe1,
      0,
      4,
      0,
      0,
      0xff,
      0xc2,
      0,
      8,
      8,
      0,
      48,
      0,
      96,
      1,
    );
    expect(coverDimensions(bytes.buffer)).toEqual([96, 48]);
    expect(coverDimensions(bytes.slice(0, -1).buffer)).toBeUndefined();
  });

  it("reads extended WebP canvas dimensions and rejects GIF", () => {
    const buffer = new ArrayBuffer(30);
    const bytes = new Uint8Array(buffer);
    bytes.set(new TextEncoder().encode("RIFF\x16\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00"));
    bytes[24] = 127;
    bytes[27] = 63;
    expect(coverDimensions(buffer)).toEqual([128, 64]);
    bytes[20] = 0x02;
    expect(coverDimensions(buffer)).toBeUndefined();
    expect(
      coverDimensions(new TextEncoder().encode("GIF89a").buffer as ArrayBuffer),
    ).toBeUndefined();
  });

  it("reads dimensions from a short lossless WebP chunk", () => {
    const bytes = Uint8Array.of(
      82,
      73,
      70,
      70,
      18,
      0,
      0,
      0,
      87,
      69,
      66,
      80,
      86,
      80,
      56,
      76,
      5,
      0,
      0,
      0,
      47,
      0,
      0,
      0,
      0,
    );
    expect(coverDimensions(bytes.buffer)).toEqual([1, 1]);
  });
});
