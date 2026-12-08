import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import axios from 'axios';
import sharp from 'sharp';
import { generateNhentaiPdf, NHENTAI_PDF_LIMITS } from '../modules/nsfw/nhentai-pdf.service';

jest.mock('axios');
const get = axios.get as jest.MockedFunction<typeof axios.get>;

let tmpDir: string;
beforeEach(async () => {
  tmpDir = await fs.mkdtemp(path.join(os.tmpdir(), 'nhentai-pdf-test-'));
});
afterEach(async () => {
  await fs.rm(tmpDir, { recursive: true, force: true });
});

function galleryHtml(pages: number, title = 'Fixture Title') {
  const data = {
    id: 1,
    media_id: '1',
    title: { english: title, japanese: '', pretty: title },
    images: {
      cover: { t: 'https://img.test/c.jpg', w: 1, h: 1 },
      thumbnail: { t: 'https://img.test/t.jpg', w: 1, h: 1 },
      pages: Array.from({ length: pages }, (_, i) => ({ t: `https://img.test/${i}.png`, w: 1, h: 1 })),
    },
    tags: [],
    num_pages: pages,
  };
  return `<html><script id="__NEXT_DATA__" type="application/json">${JSON.stringify({ props: { pageProps: { data } } })}</script></html>`;
}

// Grayscale pages are common in manga; the PDF still declares /DeviceRGB.
const image = (width: number, height: number, grayscale = false) => {
  const canvas = sharp({ create: { width, height, channels: 3, background: '#336699' } });
  return (grayscale ? canvas.toColourspace('b-w') : canvas).png().toBuffer();
};

function serve(pages: number, images: Buffer[] | ((index: number) => Promise<Buffer>)) {
  get.mockImplementation(async (url: string) => {
    if (url.startsWith('https://cin.guru/')) return { data: galleryHtml(pages) };
    const index = Number(/\/(\d+)\.png$/.exec(url)?.[1]);
    const data = Array.isArray(images) ? images[index] : await images(index);
    return { data: data.buffer.slice(data.byteOffset, data.byteOffset + data.byteLength) };
  });
}

/** Every xref entry must point at the start of its object. */
function checkXref(pdf: Buffer) {
  const text = pdf.toString('latin1');
  const startxref = Number(/startxref\n(\d+)\n%%EOF\n?$/.exec(text)?.[1]);
  const table = text.slice(startxref);
  const count = Number(/^xref\n0 (\d+)\n/.exec(table)?.[1]);
  const offsets = [...table.matchAll(/^(\d{10}) 00000 n ?\r?$/gm)].map((match) => Number(match[1]));
  expect(offsets).toHaveLength(count - 1);
  offsets.forEach((offset, index) => {
    expect(text.slice(offset, offset + `${index + 1} 0 obj`.length)).toBe(`${index + 1} 0 obj`);
  });
  return text;
}

it('writes a valid PDF to disk with one page per image', async () => {
  serve(3, await Promise.all([image(40, 60), image(50, 30, true), image(20, 20)]));
  const result = await generateNhentaiPdf('123', { tmpDir });
  try {
    expect(result).toMatchObject({ title: 'Fixture Title', pageCount: 3 });
    const pdf = await fs.readFile(result.path);
    expect(result.size).toBe(pdf.length);
    expect(pdf.subarray(0, 5).toString()).toBe('%PDF-');
    const text = checkXref(pdf);
    expect(text).toContain('/Count 3');
    expect(text).toContain('/MediaBox [0 0 40 60]');
    expect(text).toContain('/MediaBox [0 0 50 30]');
  } finally {
    await fs.rm(result.path, { force: true });
  }
});

it('downscales very wide pages so one image cannot dominate memory', async () => {
  serve(1, [await image(NHENTAI_PDF_LIMITS.maxImageWidth * 2, 100)]);
  const result = await generateNhentaiPdf('123', { tmpDir });
  try {
    const text = (await fs.readFile(result.path)).toString('latin1');
    expect(text).toContain(`/MediaBox [0 0 ${NHENTAI_PDF_LIMITS.maxImageWidth} 50]`);
  } finally {
    await fs.rm(result.path, { force: true });
  }
});

it('rejects galleries over the page limit before downloading any image', async () => {
  serve(NHENTAI_PDF_LIMITS.maxPages + 1, []);
  await expect(generateNhentaiPdf('123', { tmpDir })).rejects.toMatchObject({ statusCode: 422 });
  expect(get).toHaveBeenCalledTimes(1);
});

it('stops and removes the partial file when the PDF exceeds its size limit', async () => {
  serve(4, await Promise.all([1, 2, 3, 4].map(() => image(300, 300))));
  await expect(
    generateNhentaiPdf('123', { tmpDir, limits: { ...NHENTAI_PDF_LIMITS, maxPdfBytes: 2000 } }),
  ).rejects.toMatchObject({ statusCode: 413 });
  expect(await fs.readdir(tmpDir)).toEqual([]);
});

it('stops downloading when the request is cancelled', async () => {
  const controller = new AbortController();
  const png = await image(10, 10);
  let requested = 0;
  serve(12, async () => {
    requested++;
    if (requested === 2) controller.abort();
    return png;
  });
  await expect(generateNhentaiPdf('123', { tmpDir, signal: controller.signal })).rejects.toThrow();
  expect(requested).toBeLessThanOrEqual(NHENTAI_PDF_LIMITS.downloadConcurrency);
  expect(await fs.readdir(tmpDir)).toEqual([]);
});

it('builds one PDF at a time', async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => { release = resolve; });
  const png = await image(10, 10);
  serve(1, async () => {
    await gate;
    return png;
  });
  const first = generateNhentaiPdf('123', { tmpDir });
  await new Promise((resolve) => setImmediate(resolve));
  await expect(generateNhentaiPdf('456', { tmpDir })).rejects.toMatchObject({ statusCode: 503 });
  release();
  const result = await first;
  await fs.rm(result.path, { force: true });
});
