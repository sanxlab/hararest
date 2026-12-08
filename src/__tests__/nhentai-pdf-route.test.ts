import fs from 'node:fs/promises';
import os from 'node:os';
import path from 'node:path';
import express from 'express';
import supertest from 'supertest';
import { AppError } from '../utils/AppError';
import { errorHandler } from '../middlewares/error.middleware';
import { generateNhentaiPdf } from '../modules/nsfw/nhentai-pdf.service';
import nsfwRouter from '../modules/nsfw/nsfw.route';

jest.mock('../modules/nsfw/nhentai-pdf.service', () => ({ generateNhentaiPdf: jest.fn() }));
const generate = generateNhentaiPdf as jest.MockedFunction<typeof generateNhentaiPdf>;

const app = express().use('/api/nsfw', nsfwRouter).use(errorHandler);

it('sends the generated file with length, page count and a safe filename, then deletes it', async () => {
  const file = path.join(await fs.mkdtemp(path.join(os.tmpdir(), 'pdf-route-')), 'out.pdf');
  const body = Buffer.from('%PDF-1.4\nfixture\n%%EOF\n');
  await fs.writeFile(file, body);
  generate.mockResolvedValue({ path: file, size: body.length, title: 'Judul: Uji/Coba', pageCount: 7 });

  const response = await supertest(app).get('/api/nsfw/nhentai/pdf/123').buffer(true);
  expect(response.status).toBe(200);
  expect(response.headers['content-type']).toBe('application/pdf');
  expect(Number(response.headers['content-length'])).toBe(body.length);
  expect(response.headers['x-page-count']).toBe('7');
  expect(response.headers['content-disposition']).toBe('attachment; filename="Judul UjiCoba.pdf"');
  expect(Buffer.from(response.body)).toEqual(body);
  expect(generate).toHaveBeenCalledWith('123', expect.objectContaining({ signal: expect.any(AbortSignal) }));
  // Cleanup runs in download()'s callback, just after the response ends.
  for (let i = 0; i < 50 && await fs.access(file).then(() => true, () => false); i++) {
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
  await expect(fs.access(file)).rejects.toThrow();
});

it('reports generator errors as JSON', async () => {
  generate.mockRejectedValue(new AppError('Galeri berisi 900 halaman; batas PDF 300 halaman.', 422));
  const response = await supertest(app).get('/api/nsfw/nhentai/pdf/123');
  expect(response.status).toBe(422);
  expect(response.body.message).toContain('batas PDF');
});

it('rejects non-numeric ids before generating', async () => {
  expect((await supertest(app).get('/api/nsfw/nhentai/pdf/abc')).status).toBe(400);
  expect(generate).not.toHaveBeenCalled();
});
