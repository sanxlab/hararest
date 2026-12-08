import axios from 'axios';
import * as cheerio from 'cheerio';
import { randomBytes } from 'node:crypto';
import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import sharp from 'sharp';
import { AppError } from '../../utils/AppError';
import { publicHttpAgent, publicHttpsAgent } from '../../utils/publicAgent';
import logger from '../../utils/logger';

const UA =
  'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36';

const CIN_GURU_BASE = 'https://cin.guru';

interface PageImage {
  /** Full image URL */
  t: string;
  w: number;
  h: number;
}

interface GalleryData {
  id: number;
  media_id: string;
  title: {
    english: string;
    japanese: string;
    pretty: string;
  };
  images: {
    cover: PageImage;
    pages: PageImage[];
    thumbnail: PageImage;
  };
  tags: Array<{ type: string; name: string }>;
  num_pages: number;
}

/** Scrape cin.guru/v/{id} and extract gallery data from __NEXT_DATA__. */
export async function fetchGalleryData(id: string): Promise<GalleryData> {
  const url = `${CIN_GURU_BASE}/v/${encodeURIComponent(id)}`;
  let html: string;
  try {
    const resp = await axios.get<string>(url, {
      adapter: 'http',
      responseType: 'text',
      transformResponse: [(body: string) => body],
      timeout: 20000,
      maxContentLength: 2 * 1024 * 1024,
      maxRedirects: 3,
      proxy: false,
      httpAgent: publicHttpAgent,
      httpsAgent: publicHttpsAgent,
      headers: { 'User-Agent': UA, Accept: 'text/html' },
    });
    html = resp.data;
  } catch {
    logger.error(`cin.guru fetch failed for id=${id}`);
    throw new AppError('Gagal mengambil halaman dari cin.guru.', 502);
  }

  const $ = cheerio.load(html);
  const nextDataScript = $('#__NEXT_DATA__').html();
  if (!nextDataScript) {
    throw new AppError('Struktur halaman cin.guru berubah, __NEXT_DATA__ tidak ditemukan.', 502);
  }

  let parsed: { props?: { pageProps?: { data?: GalleryData } } };
  try {
    parsed = JSON.parse(nextDataScript) as typeof parsed;
  } catch {
    throw new AppError('Gagal mem-parse data JSON dari cin.guru.', 502);
  }

  const gallery = parsed?.props?.pageProps?.data;
  if (!gallery || !gallery.images?.pages?.length) {
    throw new AppError('Data galeri tidak ditemukan atau kosong.', 404);
  }

  return gallery;
}

export const NHENTAI_PDF_LIMITS = {
  maxPages: 300,
  maxImageBytes: 20 * 1024 * 1024,
  maxInputPixels: 50_000_000,
  maxImageWidth: 1600,
  maxPdfBytes: 200 * 1024 * 1024,
  downloadConcurrency: 4,
};
type PdfLimits = typeof NHENTAI_PDF_LIMITS;

// One PDF at a time: each holds up to downloadConcurrency source images.
let building = false;

/** Download one page and re-encode it as a bounded-width JPEG. */
async function downloadImage(imgUrl: string, limits: PdfLimits, signal?: AbortSignal) {
  const resp = await axios.get(imgUrl, {
    adapter: 'http',
    responseType: 'arraybuffer',
    timeout: 30000,
    maxContentLength: limits.maxImageBytes,
    maxRedirects: 3,
    proxy: false,
    httpAgent: publicHttpAgent,
    httpsAgent: publicHttpsAgent,
    signal,
    headers: {
      'User-Agent': UA,
      Accept: 'image/webp,image/*',
      Referer: CIN_GURU_BASE,
    },
  });
  // sharp outputs 3-channel sRGB JPEG, matching /DeviceRGB below.
  const { data, info } = await sharp(Buffer.from(resp.data as ArrayBuffer), {
    limitInputPixels: limits.maxInputPixels,
    animated: false,
  })
    .resize({ width: limits.maxImageWidth, withoutEnlargement: true })
    .jpeg({ quality: 85 })
    .toBuffer({ resolveWithObject: true });
  return { jpeg: data, width: info.width, height: info.height };
}

// ────────────────────────────────────────────────────────────
// Minimal PDF writer that appends each page to a file as it is ready, so
// memory holds one batch of images instead of the whole gallery.
// Object numbers: 1 catalog, 2 page tree, then image/content/page per page.
// ────────────────────────────────────────────────────────────
class PdfFileWriter {
  private offsets: number[] = [];
  private size = 0;
  private pages = 0;

  private constructor(private file: fs.FileHandle, private maxBytes: number) {}

  static async create(filePath: string, maxBytes: number) {
    const writer = new PdfFileWriter(await fs.open(filePath, 'wx', 0o600), maxBytes);
    await writer.write(Buffer.from('%PDF-1.4\n%\xE2\xE3\xCF\xD3\n', 'latin1'));
    return writer;
  }

  get bytes() {
    return this.size;
  }

  private async write(chunk: Buffer) {
    if (this.size + chunk.length > this.maxBytes) {
      throw new AppError('PDF melebihi batas ukuran. Coba galeri yang lebih kecil.', 413);
    }
    await this.file.write(chunk);
    this.size += chunk.length;
  }

  private async object(num: number, body: Buffer | string) {
    this.offsets[num - 1] = this.size;
    await this.write(Buffer.concat([
      Buffer.from(`${num} 0 obj\n`),
      typeof body === 'string' ? Buffer.from(body) : body,
      Buffer.from('\nendobj\n'),
    ]));
  }

  async addPage(jpeg: Buffer, width: number, height: number) {
    const base = 3 + this.pages * 3;
    await this.object(base, Buffer.concat([
      Buffer.from(
        `<< /Type /XObject /Subtype /Image /Width ${width} /Height ${height} ` +
        `/ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length ${jpeg.length} >>\nstream\n`,
      ),
      jpeg,
      Buffer.from('\nendstream'),
    ]));
    const stream = `q ${width} 0 0 ${height} 0 0 cm /Img Do Q`;
    await this.object(base + 1, `<< /Length ${stream.length} >>\nstream\n${stream}\nendstream`);
    await this.object(
      base + 2,
      `<< /Type /Page /Parent 2 0 R /MediaBox [0 0 ${width} ${height}] ` +
      `/Contents ${base + 1} 0 R /Resources << /XObject << /Img ${base} 0 R >> >> >>`,
    );
    this.pages++;
  }

  async finish() {
    const kids = Array.from({ length: this.pages }, (_, i) => `${5 + i * 3} 0 R`).join(' ');
    await this.object(1, '<< /Type /Catalog /Pages 2 0 R >>');
    await this.object(2, `<< /Type /Pages /Kids [${kids}] /Count ${this.pages} >>`);
    const xrefOffset = this.size;
    const entries = this.offsets.map((offset) => `${String(offset).padStart(10, '0')} 00000 n \n`).join('');
    await this.write(Buffer.from(
      `xref\n0 ${this.offsets.length + 1}\n0000000000 65535 f \n${entries}` +
      `trailer\n<< /Size ${this.offsets.length + 1} /Root 1 0 R >>\nstartxref\n${xrefOffset}\n%%EOF\n`,
    ));
  }

  close() {
    return this.file.close();
  }
}

export interface NhentaiPdfFile {
  /** Temporary file; the caller must delete it. */
  path: string;
  size: number;
  title: string;
  pageCount: number;
}

/**
 * Fetch a gallery from cin.guru and write it as a PDF to a temporary file.
 * Pages are downloaded in small batches and appended in order.
 */
export async function generateNhentaiPdf(
  id: string,
  options: { signal?: AbortSignal; tmpDir?: string; limits?: PdfLimits } = {},
): Promise<NhentaiPdfFile> {
  const limits = options.limits ?? NHENTAI_PDF_LIMITS;
  if (building) throw new AppError('Pembuat PDF sedang dipakai. Coba lagi sebentar lagi.', 503);
  building = true;
  let filePath: string | undefined;
  let writer: PdfFileWriter | undefined;
  try {
    const gallery = await fetchGalleryData(id);
    const pages = gallery.images.pages;
    if (pages.length > limits.maxPages) {
      throw new AppError(`Galeri berisi ${pages.length} halaman; batas PDF ${limits.maxPages} halaman.`, 422);
    }
    options.signal?.throwIfAborted();

    filePath = path.join(options.tmpDir ?? os.tmpdir(), `nhentai-${id}-${randomBytes(6).toString('hex')}.pdf`);
    writer = await PdfFileWriter.create(filePath, limits.maxPdfBytes);
    logger.info(`nhentai-pdf: building ${pages.length} pages for id=${id}`);
    for (let batch = 0; batch < pages.length; batch += limits.downloadConcurrency) {
      options.signal?.throwIfAborted();
      const slice = pages.slice(batch, batch + limits.downloadConcurrency);
      const images = await Promise.all(slice.map((page) => downloadImage(page.t, limits, options.signal)));
      for (const page of images) await writer.addPage(page.jpeg, page.width, page.height);
    }
    await writer.finish();
    const size = writer.bytes;
    await writer.close();
    writer = undefined;
    const result = {
      path: filePath,
      size,
      title: gallery.title.pretty || gallery.title.english || `nhentai-${id}`,
      pageCount: pages.length,
    };
    filePath = undefined;
    return result;
  } catch (error) {
    if (error instanceof AppError) throw error;
    if (options.signal?.aborted) throw new AppError('Pembuatan PDF dibatalkan.', 499);
    logger.error(`nhentai-pdf: page download or conversion failed for id=${id}`);
    throw new AppError('Gagal mengunduh atau mengonversi halaman galeri.', 502);
  } finally {
    await writer?.close().catch(() => undefined);
    if (filePath) await fs.rm(filePath, { force: true }).catch(() => undefined);
    building = false;
  }
}
