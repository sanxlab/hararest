jest.mock('node-fetch');
jest.mock('child_process', () => {
    const actual = jest.requireActual('child_process');
    return {
        ...actual,
        execFile: jest.fn()
    };
});

// The page extractor must never reach the real network from tests.
jest.mock('../utils/http', () => ({ getPublicPage: jest.fn() }));

import axios from 'axios';
import supertest from 'supertest';
import logger from '../utils/logger';
import { getPublicPage } from '../utils/http';
import { extractFacebookPageVideos, FacebookService } from '../modules/facebook/facebook.service';
import app from '../app';
import fetch from 'node-fetch';
import { execFile } from 'child_process';

const mockedFetch = fetch as unknown as jest.Mock;
const mockedExecFile = execFile as unknown as jest.Mock;
const mockedGetPublicPage = getPublicPage as unknown as jest.Mock;
const noVideoPage = { data: '<html></html>', config: { url: 'https://facebook.com/watch?v=123' } };

type ExecFileCallback = (error: NodeJS.ErrnoException | null, stdout: string, stderr: string) => void;

describe('Facebook Module', () => {
    beforeEach(() => {
        jest.clearAllMocks();
        mockedGetPublicPage.mockResolvedValue(noVideoPage);
    });

    describe('GET /api/facebook', () => {
        it('should return 400 if url is missing', async () => {
            const response = await supertest(app).get('/api/facebook');
            expect(response.status).toBe(400);
        });

        it('should return 403 for a disallowed facebook url', async () => {
            const response = await supertest(app).get('/api/facebook?url=https://google.com');
            expect(response.status).toBe(403);
        });
    });
});

it('falls back to yt-dlp when the page has no video and excludes silent DASH streams', async () => {
    mockedExecFile.mockReset();
    mockedGetPublicPage.mockReset();
    mockedGetPublicPage.mockResolvedValue(noVideoPage);
    mockedExecFile.mockImplementation((...args: unknown[]) => {
        const commandArgs = args[1] as string[];
        const callback = args[args.length - 1] as ExecFileCallback;
        if (commandArgs.includes('--dump-single-json')) {
            callback(null, JSON.stringify({ thumbnail: 'https://cdn.example.com/thumb.jpg', formats: [
                { format_id: 'sd', ext: 'mp4', url: 'https://cdn.example.com/sd.mp4', filesize: 1024 },
                { format_id: 'hd', ext: 'mp4', url: 'https://cdn.example.com/hd.mp4', filesize: 2048 },
                { format_id: 'dash', ext: 'mp4', url: 'https://cdn.example.com/silent.mp4', acodec: 'none' },
                { format_id: 'audio', ext: 'm4a', url: 'https://cdn.example.com/audio.m4a', vcodec: 'none' },
            ] }), '');
        } else callback(new Error(`unexpected process: ${commandArgs.join(' ')}`), '', '');
        return {} as never;
    });
    const response = await supertest(app).get('/api/facebook').query({ url: 'https://facebook.com/watch?v=123' });
    expect(response.status).toBe(200);
    expect(response.body.data.videos).toEqual([
        { quality: 'sd', url: 'https://cdn.example.com/sd.mp4', size: 1024, fSize: '1.0 KB' },
        { quality: 'hd', url: 'https://cdn.example.com/hd.mp4', size: 2048, fSize: '2.0 KB' },
    ]);
    // Only yt-dlp runs: FDown is gone (fdown.net now demands a captcha).
    expect(mockedExecFile).toHaveBeenCalledTimes(1);
});

it('explains an age-restricted or login-only video instead of failing generically', async () => {
    mockedExecFile.mockReset();
    mockedGetPublicPage.mockReset();
    mockedGetPublicPage.mockResolvedValue(noVideoPage);
    const stderr = 'WARNING: [facebook] impersonation unavailable\nERROR: [facebook] 959282120454830: This video is age-restricted and requires authentication. Use --cookies-from-browser or --cookies for the authentication.';
    mockedExecFile.mockImplementation((...args: unknown[]) => {
        (args[args.length - 1] as ExecFileCallback)(Object.assign(new Error('Command failed'), { stderr }), '', stderr);
        return {} as never;
    });
    const response = await supertest(app).get('/api/facebook').query({ url: 'https://www.facebook.com/reel/959282120454830/' });
    expect(response.status).toBe(403);
    expect(response.body.message).toBe('Video ini dibatasi umur atau privat di Facebook, jadi tidak bisa diunduh.');
});

describe('Facebook lookup through the home helper', () => {
    const reel = 'https://www.facebook.com/reel/959282120454830/';
    const blocked = 'Video ini dibatasi umur atau privat di Facebook, jadi tidak bisa diunduh.';
    const loginRequired = 'ERROR: [facebook] 959282120454830: This video is age-restricted and requires authentication.';
    const found = JSON.stringify({ thumbnail: 'https://cdn.example.com/t.jpg', formats: [
        { format_id: 'hd', ext: 'mp4', url: 'https://cdn.example.com/hd.mp4', height: null, vcodec: null, acodec: null, filesize: 2048 },
        { format_id: '1v', ext: 'mp4', url: 'https://cdn.example.com/silent.mp4', height: 1280, vcodec: 'av01', acodec: 'none', filesize: 1 },
    ] });
    let helper: jest.SpyInstance;
    let warn: jest.SpyInstance;

    const ytDlpFails = (stderr: string) => {
        mockedExecFile.mockReset();
        mockedExecFile.mockImplementation((...args: unknown[]) => {
            (args[args.length - 1] as ExecFileCallback)(Object.assign(new Error('Command failed'), { stderr }), '', stderr);
            return {} as never;
        });
    };
    // Straight to the service: the API's rate limit is not under test here.
    const lookup = (url = reel) => new FacebookService().getVideoInfo(url);

    beforeEach(() => {
        process.env.HOME_HELPER_URL = 'http://100.112.3.60:20129';
        process.env.HOME_HELPER_TOKEN = 'x'.repeat(43);
        mockedGetPublicPage.mockReset();
        mockedGetPublicPage.mockResolvedValue(noVideoPage);
        ytDlpFails(loginRequired);
        helper = jest.spyOn(axios, 'request').mockResolvedValue({ status: 200, data: found, headers: {} });
        warn = jest.spyOn(logger, 'warn');
    });
    afterEach(() => {
        delete process.env.HOME_HELPER_URL;
        delete process.env.HOME_HELPER_TOKEN;
        jest.restoreAllMocks();
    });

    it('asks the helper for a login-only video and skips silent formats', async () => {
        expect(await lookup()).toEqual({
            thumbnail: 'https://cdn.example.com/t.jpg',
            videos: [{ quality: 'hd', url: 'https://cdn.example.com/hd.mp4', size: 2048, fSize: '2.0 KB' }],
        });
        expect(helper).toHaveBeenCalledTimes(1);
        const sent = helper.mock.calls[0][0];
        expect(sent).toMatchObject({ method: 'POST', url: 'http://100.112.3.60:20129/facebook' });
        expect(JSON.parse(String(sent.data))).toEqual({ url: reel });
        // The request must end before Heroku's 30 s router limit.
        expect(sent.timeout).toBeLessThanOrEqual(22_000);
    });

    it('sends an https link because the helper refuses anything else', async () => {
        await lookup('http://www.facebook.com/reel/1/');
        expect(JSON.parse(String(helper.mock.calls[0][0].data))).toEqual({ url: 'https://www.facebook.com/reel/1/' });
    });

    it('does not use the account for a failure unrelated to login', async () => {
        ytDlpFails('ERROR: [facebook] Cannot parse data');
        await expect(lookup()).rejects.toMatchObject({ statusCode: 502 });
        expect(helper).not.toHaveBeenCalled();
    });

    it('keeps the clear message without a warning when no helper is configured', async () => {
        delete process.env.HOME_HELPER_URL;
        await expect(lookup()).rejects.toMatchObject({ statusCode: 403, message: blocked });
        expect(helper).not.toHaveBeenCalled();
        expect(warn).not.toHaveBeenCalledWith('Facebook home lookup failed', expect.anything());
    });

    it('keeps the clear message and tells the operator why the helper could not help', async () => {
        helper.mockResolvedValue({
            status: 422, data: '{"error":"lookup_failed","detail":"ERROR: [facebook] Cannot parse data"}', headers: {},
        });
        await expect(lookup()).rejects.toMatchObject({ statusCode: 403, message: blocked });
        expect(warn).toHaveBeenCalledWith('Facebook home lookup failed', {
            status: 422, error: 'lookup_failed', detail: 'ERROR: [facebook] Cannot parse data',
        });
    });

    it.each([
        ['is offline', () => Promise.reject(new Error('connect ETIMEDOUT with Bearer secret'))],
        ['answers with garbage', () => Promise.resolve({ status: 200, data: '<html>', headers: {} })],
    ])('keeps the clear message when the helper %s', async (_name, answer) => {
        helper.mockImplementation(answer);
        await expect(lookup()).rejects.toMatchObject({ statusCode: 403, message: blocked });
        expect(warn).toHaveBeenCalledWith('Facebook home lookup failed', { error: 'request_failed' });
    });

    const noVideo = 'Tidak ada video yang bisa diunduh di postingan ini.';
    const unclear = 'ERROR: [facebook] 1: No video found. Check if this post is accessible in your browser without being logged-in.';

    it('looks up the post itself when a share link lands on the login page', async () => {
        const post = 'https://www.facebook.com/story.php?story_fbid=323&id=1000';
        mockedGetPublicPage.mockResolvedValue({
            data: '<html></html>',
            config: { url: `https://www.facebook.com/login/?next=${encodeURIComponent(post)}&rdid=x` },
        });
        await lookup('https://www.facebook.com/share/p/1JwRXGzQk8/');
        expect(mockedGetPublicPage.mock.calls.at(-1)?.[0]).toBe(post);
        expect((mockedExecFile.mock.calls[0][1] as string[]).at(-1)).toBe(post);
        expect(JSON.parse(String(helper.mock.calls[0][0].data))).toEqual({ url: post });
    });

    it.each(['https://evil.example/story.php', 'file:///etc/passwd', 'not a url'])(
        'never follows a login page to %s', async (next) => {
            mockedGetPublicPage.mockResolvedValue({
                data: '<html></html>',
                config: { url: `https://www.facebook.com/login/?next=${encodeURIComponent(next)}` },
            });
            await lookup('https://www.facebook.com/share/p/1JwRXGzQk8/');
            expect(mockedGetPublicPage.mock.calls.at(-1)?.[0]).toBe('https://www.facebook.com/share/p/1JwRXGzQk8/');
        });

    it.each([
        'ERROR: [facebook] 1: No video formats found!; please report this issue',
        'ERROR: [facebook] 1: No video found; please report this issue',
        'No video found in this post',
    ])(
        'says so when the logged-in lookup sees a post without a video: %s', async (detail) => {
            helper.mockResolvedValue({
                status: 422, data: JSON.stringify({ error: 'lookup_failed', detail }), headers: {},
            });
            await expect(lookup()).rejects.toMatchObject({ statusCode: 404, message: noVideo });
            expect(warn).not.toHaveBeenCalledWith('Facebook home lookup failed', expect.anything());
        });

    // A shared post hidden from visitors looks the same to them as one without a video.
    it.each([unclear, 'ERROR: [facebook] 1: No video formats found!; please report this issue'])(
        'asks the helper when an anonymous visitor sees no video: %s', async (stderr) => {
            ytDlpFails(stderr);
            expect((await lookup()).videos).toHaveLength(1);
        });

    it('uses the same message when only silent or audio streams exist', async () => {
        helper.mockResolvedValue({ status: 200, headers: {}, data: JSON.stringify({ formats: [
            { format_id: '1v', ext: 'mp4', url: 'https://cdn.example.com/silent.mp4', acodec: 'none' },
        ] }) });
        await expect(lookup()).rejects.toMatchObject({ statusCode: 404, message: noVideo });
    });

    it('does not claim there is no video when the helper has lost its login', async () => {
        ytDlpFails(unclear);
        helper.mockResolvedValue({ status: 422, data: JSON.stringify({ error: 'lookup_failed', detail: unclear }), headers: {} });
        await expect(lookup()).rejects.toMatchObject({
            statusCode: 404,
            message: 'Video tidak ditemukan. Postingan ini mungkin tidak berisi video atau hanya bisa dilihat setelah login.',
        });
        expect(warn).toHaveBeenCalledWith('Facebook home lookup failed', { status: 422, error: 'lookup_failed', detail: unclear });
    });

    it('asks the user to retry while the helper is busy', async () => {
        helper.mockResolvedValue({ status: 429, data: '{"error":"busy"}', headers: {} });
        await expect(lookup()).rejects.toMatchObject({ statusCode: 503 });
    });
});

const pageHtml = [
    '<meta property="og:image" content="https://scontent.xx.fbcdn.net/t.jpg?a=1&amp;b=2" />',
    '"browser_native_sd_url":"https:\\/\\/video-a.xx.fbcdn.net\\/v\\/sd.mp4?efg=x\\u00253D&tag=sd",',
    '"browser_native_hd_url":"https:\\/\\/video-b.xx.fbcdn.net\\/v\\/hd.mp4?tag=hd",',
    '"browser_native_hd_url":"https:\\/\\/video-b.xx.fbcdn.net\\/v\\/hd.mp4?tag=hd"',
].join('');

describe('Facebook page extractor', () => {
    it('reads HD then SD links and decodes JSON escapes', () => {
        expect(extractFacebookPageVideos(pageHtml)).toEqual([
            { quality: 'hd', url: 'https://video-b.xx.fbcdn.net/v/hd.mp4?tag=hd' },
            { quality: 'sd', url: 'https://video-a.xx.fbcdn.net/v/sd.mp4?efg=x%3D&tag=sd' },
        ]);
    });

    it('rejects links outside the Facebook CDN or without https', () => {
        expect(extractFacebookPageVideos('"browser_native_hd_url":"https:\\/\\/evil.example.com\\/a.mp4"')).toEqual([]);
        expect(extractFacebookPageVideos('"browser_native_hd_url":"http:\\/\\/video.xx.fbcdn.net\\/a.mp4"')).toEqual([]);
        expect(extractFacebookPageVideos('"browser_native_hd_url":"https:\\/\\/fbcdn.net.evil.com\\/a.mp4"')).toEqual([]);
        expect(extractFacebookPageVideos('"browser_native_hd_url":null')).toEqual([]);
    });

    it('serves a /share/ post from the page without starting any process', async () => {
        mockedExecFile.mockReset();
        mockedGetPublicPage.mockReset();
        mockedFetch.mockReset();
        mockedGetPublicPage.mockResolvedValue({ data: pageHtml, config: { url: 'https://www.facebook.com/1/posts/2/' } });
        mockedFetch.mockResolvedValue({ ok: true, headers: { get: () => '2048' } });

        const response = await supertest(app).get('/api/facebook').query({ url: 'https://www.facebook.com/share/abc/' });

        expect(response.status).toBe(200);
        expect(response.body.data.thumbnail).toBe('https://scontent.xx.fbcdn.net/t.jpg?a=1&b=2');
        expect(response.body.data.videos.map((video: { quality: string }) => video.quality)).toEqual(['hd', 'sd']);
        expect(mockedExecFile).not.toHaveBeenCalled();
        // The resolved post URL, not the share link, is what gets scraped.
        expect(mockedGetPublicPage.mock.calls.at(-1)?.[0]).toBe('https://www.facebook.com/1/posts/2/');
    });
});
