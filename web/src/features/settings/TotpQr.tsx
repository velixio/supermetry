import { pagesSettings } from '@/messages/pagesSettings'

// Level L, versions 6 to 20: error correction codewords per block and number of
// blocks (ISO/IEC 18004, table 9). Version 20 holds 858 bytes, enough for the
// authenticator address of an email address with 254 characters.
const minVersion = 6;
const levels: readonly (readonly [number, number])[] = [
  [18, 2], [20, 2], [24, 2], [30, 2], [18, 4], [20, 4], [24, 4], [26, 4],
  [30, 4], [22, 6], [24, 6], [28, 6], [30, 6], [28, 7], [28, 8],
];

type Layout = { version: number; size: number; codewords: number; blocks: number; errorCodewords: number };

/** Codewords of a version that are left after the fixed patterns. */
function totalCodewords(version: number): number {
  const aligned = Math.floor(version / 7) + 2;
  const modules = (16 * version + 128) * version + 64 - ((25 * aligned - 10) * aligned - 55) - (version >= 7 ? 36 : 0);
  return Math.floor(modules / 8);
}

/** The smallest version that holds the bytes. */
function layoutFor(bytes: number): Layout | null {
  for (let index = 0; index < levels.length; index += 1) {
    const version = minVersion + index;
    const [errorCodewords, blocks] = levels[index]!;
    const codewords = totalCodewords(version);
    const capacity = codewords - errorCodewords * blocks - (version < 10 ? 2 : 3);
    if (bytes <= capacity) return { version, size: version * 4 + 17, codewords, blocks, errorCodewords };
  }
  return null;
}

function appendBits(target: boolean[], value: number, length: number) {
  for (let index = length - 1; index >= 0; index -= 1)
    target.push(((value >>> index) & 1) !== 0);
}

function multiply(left: number, right: number): number {
  let result = 0;
  for (let index = 0; index < 8; index += 1) {
    result = (result << 1) ^ ((result >>> 7) * 0x11d);
    result ^= ((right >>> (7 - index)) & 1) * left;
  }
  return result;
}

function divisor(degree: number): Uint8Array {
  const result = new Uint8Array(degree);
  result[degree - 1] = 1;
  let root = 1;
  for (let index = 0; index < degree; index += 1) {
    for (let offset = 0; offset < degree; offset += 1) {
      result[offset] = multiply(result[offset]!, root);
      if (offset + 1 < degree) result[offset] ^= result[offset + 1]!;
    }
    root = multiply(root, 2);
  }
  return result;
}

function remainder(data: Uint8Array, polynomial: Uint8Array): Uint8Array {
  const result = new Uint8Array(polynomial.length);
  for (const byte of data) {
    const factor = byte ^ result[0]!;
    result.copyWithin(0, 1);
    result[result.length - 1] = 0;
    for (let index = 0; index < result.length; index += 1) {
      result[index] ^= multiply(polynomial[index]!, factor);
    }
  }
  return result;
}

function payload(bytes: Uint8Array, layout: Layout): boolean[] {
  const { version, codewords: total, blocks: blockCount, errorCodewords } = layout;
  const dataCodewords = total - errorCodewords * blockCount;
  const bits: boolean[] = [];
  appendBits(bits, 0b0100, 4);
  appendBits(bits, bytes.length, version < 10 ? 8 : 16);
  for (const byte of bytes) appendBits(bits, byte, 8);
  appendBits(bits, 0, Math.min(4, dataCodewords * 8 - bits.length));
  while (bits.length % 8 !== 0) bits.push(false);
  let pad = 0xec;
  while (bits.length < dataCodewords * 8) {
    appendBits(bits, pad, 8);
    pad ^= 0xfd;
  }
  const data = Uint8Array.from(
    Array.from({ length: dataCodewords }, (_, index) =>
      bits
        .slice(index * 8, index * 8 + 8)
        .reduce((byte, bit) => (byte << 1) | Number(bit), 0),
    ),
  );
  // The last blocks hold one byte more when the data does not divide evenly.
  const shortLength = Math.floor(dataCodewords / blockCount);
  const shortBlocks = blockCount - (dataCodewords % blockCount);
  const blocks: Uint8Array[] = [];
  let start = 0;
  for (let index = 0; index < blockCount; index += 1) {
    const end = start + shortLength + (index < shortBlocks ? 0 : 1);
    blocks.push(data.slice(start, end));
    start = end;
  }
  const polynomial = divisor(errorCodewords);
  const checks = blocks.map((block) => remainder(block, polynomial));
  const codewords: number[] = [];
  for (let index = 0; index <= shortLength; index += 1) {
    for (const block of blocks) if (index < block.length) codewords.push(block[index]!);
  }
  for (let index = 0; index < errorCodewords; index += 1) {
    for (const check of checks) codewords.push(check[index]!);
  }
  const result: boolean[] = [];
  for (const byte of codewords) appendBits(result, byte, 8);
  return result;
}

function formatBits(): number {
  const data = 0b01 << 3;
  let value = data << 10;
  for (let bit = 14; bit >= 10; bit -= 1) {
    if (((value >>> bit) & 1) !== 0) value ^= 0x537 << (bit - 10);
  }
  return ((data << 10) | value) ^ 0x5412;
}

function versionBits(version: number): number {
  let value = version << 12;
  for (let bit = 17; bit >= 12; bit -= 1) {
    if (((value >>> bit) & 1) !== 0) value ^= 0x1f25 << (bit - 12);
  }
  return (version << 12) | value;
}

function alignmentPositions(version: number, size: number): number[] {
  const count = Math.floor(version / 7) + 2;
  const step = Math.ceil((size - 13) / (count * 2 - 2)) * 2;
  return [6, ...Array.from({ length: count - 1 }, (_, index) => size - 7 - (count - 2 - index) * step)];
}

function setModule(
  matrix: boolean[][],
  reserved: boolean[][],
  x: number,
  y: number,
  dark: boolean,
) {
  if (x < 0 || y < 0 || x >= matrix.length || y >= matrix.length) return;
  matrix[y]![x] = dark;
  reserved[y]![x] = true;
}

function drawFinder(
  matrix: boolean[][],
  reserved: boolean[][],
  centerX: number,
  centerY: number,
) {
  for (let y = -4; y <= 4; y += 1) {
    for (let x = -4; x <= 4; x += 1) {
      const distance = Math.max(Math.abs(x), Math.abs(y));
      setModule(
        matrix,
        reserved,
        centerX + x,
        centerY + y,
        distance !== 2 && distance !== 4,
      );
    }
  }
}

function drawAlignment(
  matrix: boolean[][],
  reserved: boolean[][],
  centerX: number,
  centerY: number,
) {
  for (let y = -2; y <= 2; y += 1) {
    for (let x = -2; x <= 2; x += 1) {
      setModule(
        matrix,
        reserved,
        centerX + x,
        centerY + y,
        Math.max(Math.abs(x), Math.abs(y)) !== 1,
      );
    }
  }
}

/**
 * Encodes a QR matrix locally; no TOTP secret leaves the browser. The size grows
 * with the text. Throws when the text is longer than 858 bytes.
 */
export function encodeQrMatrix(value: string): boolean[][] {
  const bytes = new TextEncoder().encode(value);
  const layout = layoutFor(bytes.length);
  if (!layout) throw new Error(pagesSettings.totp.urlTooLong);
  const { version, size } = layout;
  const matrix = Array.from({ length: size }, () =>
    Array.from({ length: size }, () => false),
  );
  const reserved = Array.from({ length: size }, () =>
    Array.from({ length: size }, () => false),
  );
  drawFinder(matrix, reserved, 3, 3);
  drawFinder(matrix, reserved, size - 4, 3);
  drawFinder(matrix, reserved, 3, size - 4);
  const positions = alignmentPositions(version, size);
  const last = positions.length - 1;
  positions.forEach((y, row) => positions.forEach((x, column) => {
    const finder = (row === 0 && (column === 0 || column === last)) || (row === last && column === 0);
    if (!finder) drawAlignment(matrix, reserved, x, y);
  }));
  for (let index = 8; index < size - 8; index += 1) {
    setModule(matrix, reserved, 6, index, index % 2 === 0);
    setModule(matrix, reserved, index, 6, index % 2 === 0);
  }
  for (let index = 0; index < 9; index += 1) {
    if (index !== 6) {
      setModule(matrix, reserved, 8, index, false);
      setModule(matrix, reserved, index, 8, false);
    }
  }
  for (let index = 0; index < 8; index += 1) {
    setModule(matrix, reserved, size - 1 - index, 8, false);
    setModule(matrix, reserved, 8, size - 1 - index, false);
  }
  setModule(matrix, reserved, 8, size - 8, true);

  if (version >= 7) {
    const info = versionBits(version);
    for (let index = 0; index < 18; index += 1) {
      const dark = ((info >>> index) & 1) !== 0;
      const near = Math.floor(index / 3);
      const far = size - 11 + (index % 3);
      setModule(matrix, reserved, far, near, dark);
      setModule(matrix, reserved, near, far, dark);
    }
  }

  const bits = payload(bytes, layout);
  let bitIndex = 0;
  let upward = true;
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right -= 1;
    for (let offset = 0; offset < size; offset += 1) {
      const y = upward ? size - 1 - offset : offset;
      for (let column = 0; column < 2; column += 1) {
        const x = right - column;
        if (reserved[y]![x]) continue;
        matrix[y]![x] = (bits[bitIndex] ?? false) !== ((x + y) % 2 === 0);
        bitIndex += 1;
      }
    }
    upward = !upward;
  }

  const format = formatBits();
  const formatBit = (index: number) => ((format >>> index) & 1) !== 0;
  for (let index = 0; index <= 5; index += 1)
    matrix[index]![8] = formatBit(index);
  matrix[7]![8] = formatBit(6);
  matrix[8]![8] = formatBit(7);
  matrix[8]![7] = formatBit(8);
  for (let index = 9; index < 15; index += 1)
    matrix[8]![14 - index] = formatBit(index);
  for (let index = 0; index < 8; index += 1)
    matrix[8]![size - 1 - index] = formatBit(index);
  for (let index = 8; index < 15; index += 1)
    matrix[size - 15 + index]![8] = formatBit(index);
  return matrix;
}

export function TotpQr({ uri }: { uri: string }) {
  let matrix: boolean[][];
  try {
    matrix = encodeQrMatrix(uri);
  } catch {
    // The key can still be typed in, so the page has to stay usable.
    return <p role="status" className="text-sm text-muted-foreground">{pagesSettings.totp.urlTooLong}</p>;
  }
  const total = matrix.length + 8;
  return (
    <svg
      aria-label={pagesSettings.totp.qrLabel}
      className="size-56 max-w-full bg-white p-2"
      role="img"
      viewBox={`-4 -4 ${total} ${total}`}
      xmlns="http://www.w3.org/2000/svg"
    >
      <rect x="-4" y="-4" width={total} height={total} fill="white" />
      <path
        d={matrix.flatMap((row, y) => row.map((filled, x) => (filled ? `M${x} ${y}h1v1h-1z` : ""))).join("")}
        fill="black"
        shapeRendering="crispEdges"
      />
    </svg>
  );
}
