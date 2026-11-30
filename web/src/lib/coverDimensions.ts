// Read encoded dimensions before giving an untrusted image to the decoder.
export function coverDimensions(buffer: ArrayBuffer): [number, number] | undefined {
  const bytes = new Uint8Array(buffer);
  const view = new DataView(buffer);
  const text = (offset: number, length: number) =>
    String.fromCharCode(...bytes.subarray(offset, offset + length));
  if (
    bytes.length >= 24 &&
    bytes[0] === 137 &&
    text(1, 3) === "PNG" &&
    view.getUint32(4) === 0x0d0a1a0a &&
    text(12, 4) === "IHDR"
  ) {
    return [view.getUint32(16), view.getUint32(20)];
  }
  if (bytes.length >= 20 && text(0, 4) === "RIFF" && text(8, 4) === "WEBP") {
    const chunkSize = view.getUint32(16, true);
    if (chunkSize > bytes.length - 20) return;
    switch (text(12, 4)) {
      case "VP8X":
        if (chunkSize < 10 || (bytes[20] & 2) !== 0) return;
        return [
          1 + bytes[24] + (bytes[25] << 8) + (bytes[26] << 16),
          1 + bytes[27] + (bytes[28] << 8) + (bytes[29] << 16),
        ];
      case "VP8L": {
        if (chunkSize < 5 || bytes[20] !== 0x2f) return;
        const packed = view.getUint32(21, true);
        return [1 + (packed & 0x3fff), 1 + ((packed >>> 14) & 0x3fff)];
      }
      case "VP8 ":
        if (chunkSize < 10 || text(23, 3) !== "\x9d\x01\x2a") return;
        return [view.getUint16(26, true) & 0x3fff, view.getUint16(28, true) & 0x3fff];
    }
  }
  if (bytes[0] !== 0xff || bytes[1] !== 0xd8) return;
  for (let offset = 2; offset + 3 < bytes.length;) {
    if (bytes[offset++] !== 0xff) return;
    while (bytes[offset] === 0xff) offset++;
    const marker = bytes[offset++];
    if (marker === 0xda || marker === 0xd9 || offset + 2 > bytes.length) return;
    const length = view.getUint16(offset);
    if (length < 2 || offset + length > bytes.length) return;
    if (marker >= 0xc0 && marker <= 0xcf && ![0xc4, 0xc8, 0xcc].includes(marker)) {
      if (length < 7) return;
      return [view.getUint16(offset + 5), view.getUint16(offset + 3)];
    }
    offset += length;
  }
}
