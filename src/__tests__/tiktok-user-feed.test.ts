import { execFile } from 'child_process';
import axios from 'axios';
import * as dns from 'dns/promises';
import express from 'express';
import supertest from 'supertest';
import { errorHandler } from '../middlewares/error.middleware';
import { validateQuery } from '../middlewares/query.middleware';
import tiktokRouter from '../modules/tiktok/tiktok.route';
import { tiktokUserFeed } from '../modules/tiktok/tiktok.user-feed';
import logger from '../utils/logger';
import { scraperProcesses } from '../utils/scraperProcesses';

jest.mock('axios');
jest.mock('child_process', () => {
  const mock = jest.fn();
  // Match execFile's real promisify adapter: output is returned, or attached to the error.
  Object.assign(mock, {
    [Symbol.for('nodejs.util.promisify.custom')]: (...args: unknown[]) => new Promise((resolve, reject) => {
      mock(...args, (error: Error | null, stdout = '', stderr = '') => {
        if (error) reject(Object.assign(error, { stdout, stderr }));
        else resolve({ stdout, stderr });
      });
    }),
  });
  return { ...jest.requireActual('child_process'), execFile: mock };
});

// The routes as mounted in app.ts, without the rate limiter.
const app = express().use(validateQuery).use('/api/tiktok', tiktokRouter).use(errorHandler);
const embedPage = jest.mocked(axios).get as jest.Mock;
const ytDlp = execFile as unknown as jest.Mock;

// TikTok's public embed page, which carries about ten recent posts as JSON.
const embed = (videos: (object | null)[]) => ({
  status: 200,
  headers: {},
  data: `<!DOCTYPE html><script id="__FRONTITY_CONNECT_STATE__" type="application/json">${JSON.stringify({
    source: {
      data: {
        '/embed/@khaby.lame': {
          userInfo: {
            id: '127905465618821121', uniqueId: 'khaby.lame', nickname: 'Khabane lame',
            avatarThumbUrl: 'https://p16.example/avatar.jpeg',
          },
          videoList: videos,
        },
        strategy: {},
      },
    },
  })}</script>`,
});
const embedVideo = (id: number, extra: object = {}) => ({
  id: String(id), desc: `Embed ${id}`, coverUrl: `https://p16.example/${id}.jpeg`, playCount: 1000 + id, privateItem: false, ...extra,
});
const line = (id: number) => `${JSON.stringify({
  id: String(id), title: 'Judul terpotong...', description: `Judul lengkap ${id}`, duration: 27, timestamp: 1797874809,
  view_count: 5500000, repost_count: 10, comment_count: 20,
  uploader: 'khaby.lame', uploader_id: '127905465618821121', channel: 'Khabane lame',
  track: 'original sound', artists: ['Khabane lame'],
  thumbnails: [{ id: 'dynamicCover', url: 'https://p16.example/moving.webp' }, { id: 'cover', url: `https://p16.example/${id}.jpeg` }],
})}\n`;
const lines = (from: number, count: number) => Array.from({ length: count }, (_, index) => line(from + index)).join('');

type Callback = (error: Error | null, stdout?: string, stderr?: string) => void;
const answer = (stdout: string, error: Error | null = null, stderr = '') =>
  ytDlp.mockImplementation((_file: string, _args: string[], _options: object, callback: Callback) => callback(error, stdout, stderr));
const listArgs = () => ytDlp.mock.calls[0][1] as string[];
const get = (query: Record<string, string>) => supertest(app).get('/api/tiktok/user').query(query);

beforeEach(() => {
  (dns.lookup as jest.Mock).mockResolvedValue([{ address: '93.184.216.34', family: 4 }]);
  embedPage.mockReset().mockResolvedValue(embed([embedVideo(1), embedVideo(2)]));
  ytDlp.mockReset();
});
afterEach(() => jest.useRealTimers());

describe('GET /api/tiktok/user', () => {
  it('lists the latest posts with their duration and offers the next page', async () => {
    answer(lines(1, 16));
    const response = await get({ username: 'khaby.lame' });

    expect(response.status).toBe(200);
    expect(response.body.data).toMatchObject({ nextId: '15', next: true });
    expect(response.body.data.lists).toHaveLength(15);
    expect(response.body.data.lists[0]).toEqual({
      id: '1', region: '', title: 'Judul lengkap 1', cover: 'https://p16.example/1.jpeg', duration: 27, size: 0,
      video: null, images: null, music: '',
      musicInfo: { id: '', name: 'original sound', cover: '', author: 'Khabane lame', duration: 0 },
      played: 5500000, comments: 20, share: 10, download: 0, uploaded: 1797874809,
      author: {
        id: '127905465618821121', username: 'khaby.lame', nickname: 'Khabane lame', avatar: 'https://p16.example/avatar.jpeg',
      },
    });
    expect(listArgs()[listArgs().indexOf('--playlist-items') + 1]).toBe('1:16');
    expect(listArgs()).toContain('--ignore-config');
    expect(listArgs().slice(-2)).toEqual(['--', 'https://www.tiktok.com/@khaby.lame']);
  });

  it('continues from the cursor and stops at the last post', async () => {
    answer(lines(16, 4));
    const response = await get({ username: 'khaby.lame', cursor: '15' });

    expect(response.body.data.lists.map((post: { id: string }) => post.id)).toEqual(['16', '17', '18', '19']);
    expect(response.body.data).toMatchObject({ nextId: '', next: false });
    expect(listArgs()[listArgs().indexOf('--playlist-items') + 1]).toBe('16:31');
  });

  it('answers an empty page when the cursor is past the last post', async () => {
    answer('');
    const response = await get({ username: 'khaby.lame', cursor: '30' });
    expect(response.status).toBe(200);
    expect(response.body.data).toEqual({ lists: [], nextId: '', next: false });
  });

  // TikTok answers 400 for "@Khaby.Lame" although the account exists.
  it('looks the account up in lower case and without the leading @', async () => {
    answer(lines(1, 1));
    expect((await get({ username: '@Khaby.Lame' })).status).toBe(200);
    expect(embedPage.mock.calls[0][0]).toBe('https://www.tiktok.com/embed/@khaby.lame');
    expect(listArgs().at(-1)).toBe('https://www.tiktok.com/@khaby.lame');
  });

  it.each([400, 404])('says the account is missing or private without starting yt-dlp (embed %i)', async (status) => {
    embedPage.mockRejectedValue({ response: { status } });
    const response = await get({ username: 'tidak.ada' });
    expect(response.status).toBe(404);
    expect(response.body.message).toBe('Akun TikTok tidak ditemukan atau bersifat privat.');
    expect(ytDlp).not.toHaveBeenCalled();
  });

  it('returns an empty list for an account without public posts', async () => {
    embedPage.mockResolvedValue(embed([]));
    const response = await get({ username: 'khaby.lame' });
    expect(response.status).toBe(200);
    expect(response.body.data).toEqual({ lists: [], nextId: '', next: false });
    expect(ytDlp).not.toHaveBeenCalled();
  });

  it('falls back to the posts on the embed page when yt-dlp is refused', async () => {
    embedPage.mockResolvedValue(embed([embedVideo(1), null, embedVideo(2, { privateItem: true }), embedVideo(3)]));
    answer('', new Error('Command failed'), 'ERROR: [tiktok:user] khaby.lame: HTTP Error 403: Forbidden');
    const response = await get({ username: 'khaby.lame' });

    expect(response.status).toBe(200);
    expect(response.body.data).toMatchObject({ nextId: '', next: false });
    expect(response.body.data.lists.map((post: { id: string }) => post.id)).toEqual(['1', '3']);
    expect(response.body.data.lists[0]).toMatchObject({
      title: 'Embed 1', cover: 'https://p16.example/1.jpeg', played: 1001, author: { username: 'khaby.lame', nickname: 'Khabane lame' },
    });
  });

  // The reason is the only way to tell a blocked address from a broken install.
  it.each([
    ['yt-dlp reports', new Error('Command failed: yt-dlp'), 'WARNING: x\nERROR: khaby.lame: HTTP Error 429: Too Many Requests\n', 'ERROR: khaby.lame: HTTP Error 429: Too Many Requests'],
    ['starting it causes', new Error('spawn ./bin/yt-dlp ENOENT'), '', 'spawn ./bin/yt-dlp ENOENT'],
  ])('logs the failure %s', async (_case, error, stderr, detail) => {
    const warn = jest.spyOn(logger, 'warn').mockReturnValue(logger);
    answer('', error, stderr);
    await get({ username: 'khaby.lame' });
    expect(warn).toHaveBeenCalledWith('yt-dlp could not list a TikTok account', expect.objectContaining({ detail }));
    warn.mockRestore();
  });

  it('keeps the posts yt-dlp listed before it ran out of time', async () => {
    const killed = Object.assign(new Error('Command failed'), { killed: true, signal: 'SIGKILL' });
    answer(`${lines(16, 6)}{"id": "22", "tit`, killed);
    const response = await get({ username: 'khaby.lame', cursor: '15' });
    expect(response.status).toBe(200);
    expect(response.body.data.lists).toHaveLength(6);
    expect(response.body.data).toMatchObject({ nextId: '21', next: true });
  });

  it('explains a failed later page, which the embed page cannot replace', async () => {
    answer('', new Error('Command failed'), 'ERROR: HTTP Error 403: Forbidden');
    const response = await get({ username: 'khaby.lame', cursor: '15' });
    expect(response.status).toBe(503);
    expect(response.body.message).toBe('Daftar video TikTok sedang tidak bisa diambil. Coba lagi nanti.');
  });

  it.each([
    ['is refused', () => embedPage.mockRejectedValue({ response: { status: 403 } })],
    ['times out', () => embedPage.mockRejectedValue(new Error('timeout of 3000ms exceeded'))],
    ['is a challenge page', () => embedPage.mockResolvedValue({ status: 200, headers: {}, data: '<html>_wafchallengeid</html>' })],
    ['has broken data', () => embedPage.mockResolvedValue({ status: 200, headers: {}, data: '<script id="__FRONTITY_CONNECT_STATE__">{oops</script>' })],
  ])('still tries yt-dlp when the embed page %s', async (_case, arrange) => {
    arrange();
    answer(lines(1, 3));
    const response = await get({ username: 'khaby.lame' });
    expect(response.status).toBe(200);
    expect(response.body.data.lists).toHaveLength(3);

    answer('', new Error('Command failed'), 'ERROR: Unable to extract secondary user ID');
    const failed = await get({ username: 'khaby.lame' });
    expect(failed.status).toBe(503);
    expect(failed.body.message).toBe('Daftar video TikTok sedang tidak bisa diambil. Coba lagi nanti.');
  });

  // From Heroku, about three in ten reads of the embed page fail, and asking again helps.
  describe('when the embed page cannot be read at first', () => {
    beforeEach(() => { embedPage.mockRejectedValueOnce({ response: { status: 429 } }); });

    it.each<Record<string, string>>([{}, { cursor: '15' }])('still says that the account is missing or private (%j)', async (page) => {
      embedPage.mockRejectedValue({ response: { status: 400 } });
      answer('', new Error('Command failed'), 'ERROR: Unable to extract secondary user ID');
      const response = await get({ username: 'tidak.ada', ...page });
      expect(response.status).toBe(404);
      expect(response.body.message).toBe('Akun TikTok tidak ditemukan atau bersifat privat.');
    });

    it('still falls back to its posts when yt-dlp is refused', async () => {
      answer('', new Error('Command failed'), 'ERROR: HTTP Error 403: Forbidden');
      const response = await get({ username: 'khaby.lame' });
      expect(response.status).toBe(200);
      expect(response.body.data.lists.map((post: { id: string }) => post.id)).toEqual(['1', '2']);
    });

    it('does not read it again when yt-dlp lists the posts', async () => {
      answer(lines(1, 3));
      expect((await get({ username: 'khaby.lame' })).body.data.lists).toHaveLength(3);
      expect(embedPage).toHaveBeenCalledTimes(1);
    });
  });

  // Heroku cuts a request off after 30 seconds. The wait for a slot is 5 seconds, see the last test.
  it('has time for every step, even when each one runs into its limit', async () => {
    embedPage.mockRejectedValue(new Error('timeout exceeded'));
    answer('', Object.assign(new Error('Command failed'), { killed: true, signal: 'SIGKILL' }));
    expect((await get({ username: 'khaby.lame' })).status).toBe(503);
    const reads = embedPage.mock.calls.map(([, options]: [string, { timeout: number }]) => options.timeout);
    const listing = (ytDlp.mock.calls[0][2] as { timeout: number }).timeout;
    expect(reads.reduce((total, limit) => total + limit, 5_000 + listing)).toBeLessThanOrEqual(28_000);
  });

  it.each(['--exec=id', 'a b', '../admin', 'a/b', 'a?b', 'kucing🐱', 'a'.repeat(25), '@'])('rejects the username %p before any request', async (username) => {
    const response = await get({ username });
    expect(response.status).toBe(400);
    expect(response.body.message).toBe('Username TikTok tidak valid.');
    expect(embedPage).not.toHaveBeenCalled();
    expect(ytDlp).not.toHaveBeenCalled();
  });

  it.each(['abc', '-1', '1.5', '1e2', '151', '1700000000000'])('rejects the cursor %p before any request', async (cursor) => {
    const response = await get({ username: 'khaby.lame', cursor });
    expect(response.status).toBe(400);
    expect(response.body.message).toBe('Cursor TikTok tidak valid.');
    expect(embedPage).not.toHaveBeenCalled();
    expect(ytDlp).not.toHaveBeenCalled();
  });

  it('stops offering pages at the depth limit', async () => {
    answer(lines(151, 16));
    const response = await get({ username: 'khaby.lame', cursor: '150' });
    expect(response.body.data.lists).toHaveLength(15);
    expect(response.body.data).toMatchObject({ nextId: '', next: false });
  });
});

describe('while every scraper slot is taken', () => {
  // Heroku cuts a request off after 30 seconds, so this one may not queue for a full minute.
  it('answers from the embed page, or says the server is busy', async () => {
    let free!: () => void;
    const taken = new Promise<void>((resolve) => { free = resolve; });
    jest.useFakeTimers();
    const holders = Array.from({ length: 2 }, () => scraperProcesses.run(() => taken));
    try {
      const first = tiktokUserFeed('khaby.lame');
      const later = expect(tiktokUserFeed('khaby.lame', '15')).rejects.toMatchObject({
        statusCode: 503, message: expect.stringContaining('Coba lagi sebentar'),
      });
      await jest.advanceTimersByTimeAsync(5_000);
      expect((await first).lists.map((post) => post.id)).toEqual(['1', '2']);
      await later;
      expect(ytDlp).not.toHaveBeenCalled();
    } finally {
      free();
      await Promise.all(holders);
    }
  });
});
