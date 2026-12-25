import supertest from 'supertest';
import app from '../app';
import * as child_process from 'child_process';
import fs from 'fs';
import os from 'os';
import path from 'path';
import { EventEmitter } from 'node:events';
import { YoutubeService, YOUTUBE_LIMITS, buildVideoSelection, videoQualityLabel } from '../modules/youtube/youtube.service';
import { homeCookieSync } from '../modules/youtube/youtube.cookie-sync';
import { config } from '../config/default';
import logger from '../utils/logger';

// Mock child_process
jest.mock('child_process');
const mockExecFile = child_process.execFile as unknown as jest.Mock;

describe('Youtube Module', () => {
    beforeEach(() => {
        jest.clearAllMocks();
    });

    describe('GET /api/youtube/info', () => {
        it('should return video info for a valid URL', async () => {
            const mockOutput = JSON.stringify({
                id: 'video123',
                title: 'Test Video',
                description: 'Description',
                duration: 60,
                view_count: 100,
                like_count: 10,
                comment_count: 5,
                upload_date: '20230101',
                channel_id: 'channel123',
                uploader_id: 'handle',
                uploader: 'Channel Name',
                channel_follower_count: 1000,
                channel_is_verified: true,
                formats: [
                    { ext: 'mp4', height: 720 },
                    { ext: 'mp4', height: 480 },
                    { ext: 'mp4', height: 1080 },
                ],
            });

            mockExecFile.mockImplementation(
                (
                    _file: string,
                    _args: string[],
                    _options: object,
                    callback: (error: Error | null, stdout: string, stderr: string) => void
                ) => {
                    callback(null, mockOutput, '');
                }
            );

            const response = await supertest(app).get('/api/youtube/info?url=http://youtube.com/watch?v=video123');

            expect(response.status).toBe(200);
            expect(response.body.status).toBe('success');
            expect(response.body.data.id).toBe('video123');
            expect(response.body.data.title).toBe('Test Video');
            expect(response.body.data.videos).toEqual(['480p', '720p', '1080p']);
            expect(mockExecFile.mock.calls[0][1]).toContain('--no-playlist');
        });

        it('should return 400 if url is missing', async () => {
            const response = await supertest(app).get('/api/youtube/info');
            expect(response.status).toBe(400);
        });
    });

    describe('yt-dlp process arguments', () => {
        it.each(['', 'https://pot.example.com'])('uses the configured optional PO token provider: %s', async (provider) => {
            const previous = config.youtube.potProviderUrl;
            config.youtube.potProviderUrl = provider;
            mockExecFile.mockImplementation((_file: string, _args: string[], _options: object,
                callback: (error: Error | null, stdout: string, stderr: string) => void) => {
                callback(null, JSON.stringify({ id: 'video123', formats: [] }), '');
            });
            try {
                await new YoutubeService().getInfo('https://youtube.com/watch?v=video123');
                const args = mockExecFile.mock.calls[0][1] as string[];
                if (provider) {
                    expect(args.slice(args.indexOf('--extractor-args'), args.indexOf('--extractor-args') + 2))
                        .toEqual(['--extractor-args', `youtubepot-bgutilhttp:base_url=${provider}`]);
                } else {
                    expect(args).not.toContain('--extractor-args');
                }
            } finally {
                config.youtube.potProviderUrl = previous;
            }
        });

        it('bounds network waits so a dead media connection fails fast', async () => {
            mockExecFile.mockImplementation((_file: string, _args: string[], _options: object,
                callback: (error: Error | null, stdout: string, stderr: string) => void) => {
                callback(null, JSON.stringify({ id: 'video123', formats: [] }), '');
            });
            await new YoutubeService().getInfo('https://youtube.com/watch?v=video123');
            const args = mockExecFile.mock.calls[0][1] as string[];
            for (const [flag, value] of [['--socket-timeout', '15'], ['--retries', '2'], ['--fragment-retries', '2']]) {
                expect(args[args.indexOf(flag) + 1]).toBe(value);
            }
        });

        it('does not pass an empty cookie file to yt-dlp', async () => {
            const cookieDir = fs.mkdtempSync(path.join(os.tmpdir(), 'youtube-empty-cookie-'));
            const cookiePath = path.join(cookieDir, 'cookies.txt');
            fs.writeFileSync(cookiePath, '');

            mockExecFile.mockImplementation(
                (
                    _file: string,
                    _args: string[],
                    _options: object,
                    callback: (error: Error | null, stdout: string, stderr: string) => void
                ) => {
                    callback(null, JSON.stringify({ id: 'video123', formats: [] }), '');
                }
            );

            const service = new YoutubeService();
            (service as unknown as { cookiePath: string }).cookiePath = cookiePath;

            await expect(service.getInfo('https://youtube.com/watch?v=video123')).resolves.toMatchObject({ id: 'video123' });
            expect(mockExecFile).toHaveBeenCalledWith(
                expect.any(String),
                expect.not.arrayContaining(['--cookies']),
                expect.any(Object),
                expect.any(Function)
            );

            fs.rmSync(cookieDir, { recursive: true, force: true });
        });

        it('uses the 360p format selector as structured execFile arguments', async () => {
            mockExecFile.mockImplementation(
                (
                    _file: string,
                    _args: string[],
                    _options: object,
                    callback: (error: Error | null, stdout: string, stderr: string) => void
                ) => {
                    const output = _args[_args.indexOf('-o') + 1].replace('%(ext)s', 'mp4');
                    fs.writeFileSync(output, 'video');
                    callback(null, output + '\n', '');
                }
            );

            const service = new YoutubeService();
            const output = await service.downloadVideo('https://youtube.com/watch?v=video123');
            expect(fs.readFileSync(output, 'utf8')).toBe('video');
            fs.unlinkSync(output);

            expect(mockExecFile).toHaveBeenCalledWith(
                expect.any(String),
                expect.arrayContaining(['-f', '18/bv*+ba/b', '-S', 'res:360,vcodec:h264,ext:mp4:m4a']),
                expect.any(Object),
                expect.any(Function)
            );
        });

        it('retries a cookie-backed HTTP 403 once without cookies', async () => {
            const cookieDir = fs.mkdtempSync(path.join(os.tmpdir(), 'youtube-cookie-'));
            const cookiePath = path.join(cookieDir, 'cookies.txt');
            fs.writeFileSync(cookiePath, '# Netscape HTTP Cookie File\n');

            mockExecFile
                .mockImplementationOnce(
                    (
                        _file: string,
                        _args: string[],
                        _options: object,
                        callback: (error: Error | null, stdout: string, stderr: string) => void
                    ) => {
                        callback(new Error('HTTP Error 403: Forbidden'), '', 'ERROR: HTTP Error 403: Forbidden');
                    }
                )
                .mockImplementationOnce(
                    (
                        _file: string,
                        _args: string[],
                        _options: object,
                        callback: (error: Error | null, stdout: string, stderr: string) => void
                    ) => {
                        const output = _args[_args.indexOf('-o') + 1].replace('%(ext)s', 'mp4');
                        fs.writeFileSync(output, 'retried-video');
                        callback(null, output + '\n', '');
                    }
                );

            const service = new YoutubeService();
            (service as unknown as { cookiePath: string }).cookiePath = cookiePath;

            const output = await service.downloadVideo('https://youtube.com/watch?v=video123');
            expect(fs.readFileSync(output, 'utf8')).toBe('retried-video');
            fs.unlinkSync(output);
            expect(mockExecFile).toHaveBeenNthCalledWith(
                1,
                expect.any(String),
                expect.arrayContaining(['--cookies', cookiePath]),
                expect.any(Object),
                expect.any(Function)
            );
            expect(mockExecFile).toHaveBeenNthCalledWith(
                2,
                expect.any(String),
                expect.not.arrayContaining(['--cookies']),
                expect.any(Object),
                expect.any(Function)
            );

            fs.rmSync(cookieDir, { recursive: true, force: true });
        });

        it('retries a bot check once with cookies refreshed from the home helper', async () => {
            const cookieDir = fs.mkdtempSync(path.join(os.tmpdir(), 'youtube-home-cookie-'));
            const cookiePath = path.join(cookieDir, 'cookies.txt');
            const refresh = jest.spyOn(homeCookieSync, 'refresh').mockImplementation(async () => {
                fs.writeFileSync(cookiePath, '# Netscape HTTP Cookie File\n');
                return true;
            });
            const notify = jest.spyOn(homeCookieSync, 'notifyLocalChange').mockImplementation(() => {});
            mockExecFile
                .mockImplementationOnce((_file: string, _args: string[], _options: object,
                    callback: (error: Error | null, stdout: string, stderr: string) => void) => {
                    callback(new Error('failed'), '', "ERROR: Sign in to confirm you're not a bot");
                })
                .mockImplementationOnce((_file: string, _args: string[], _options: object,
                    callback: (error: Error | null, stdout: string, stderr: string) => void) => {
                    callback(null, JSON.stringify({ id: 'video123', formats: [] }), '');
                });
            const service = new YoutubeService();
            (service as unknown as { cookiePath: string }).cookiePath = cookiePath;
            try {
                await expect(service.getInfo('https://youtube.com/watch?v=video123')).resolves.toMatchObject({ id: 'video123' });
                expect(refresh).toHaveBeenCalledTimes(1);
                expect(notify).toHaveBeenCalledTimes(1);
                expect(mockExecFile.mock.calls[0][1]).not.toContain('--cookies');
                expect(mockExecFile.mock.calls[1][1]).toEqual(expect.arrayContaining(['--cookies', cookiePath]));
            } finally {
                refresh.mockRestore();
                notify.mockRestore();
                fs.rmSync(cookieDir, { recursive: true, force: true });
            }
        });

        it('does not retry a bot check when the home helper has no newer cookies', async () => {
            const refresh = jest.spyOn(homeCookieSync, 'refresh').mockResolvedValue(false);
            mockExecFile.mockImplementationOnce((_file: string, _args: string[], _options: object,
                callback: (error: Error | null, stdout: string, stderr: string) => void) => {
                callback(new Error('failed'), '', "ERROR: Sign in to confirm you're not a bot");
            });
            const service = new YoutubeService();
            (service as unknown as { cookiePath: string }).cookiePath = path.join(os.tmpdir(), 'absent-home-cookie');
            try {
                await expect(service.getInfo('https://youtube.com/watch?v=video123')).rejects.toMatchObject({ statusCode: 500 });
                expect(mockExecFile).toHaveBeenCalledTimes(1);
            } finally {
                refresh.mockRestore();
            }
        });
    });
});

describe('YouTube download lifecycle', () => {
    let directory: string;
    let service: YoutubeService;
    beforeEach(() => {
        mockExecFile.mockReset();
        directory = fs.mkdtempSync(path.join(os.tmpdir(), 'youtube-regression-'));
        service = new YoutubeService();
        Object.assign(service, { tmpDir: directory, cookiePath: path.join(directory, 'absent-cookies') });
    });
    afterEach(() => {
        jest.restoreAllMocks();
        fs.rmSync(directory, { recursive: true, force: true });
    });

    it('isolates simultaneous downloads even with the same timestamp', async () => {
        jest.spyOn(Date, 'now').mockReturnValue(123456789);
        mockExecFile.mockImplementation((_file: string, args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) => {
            const extension = args.includes('--extract-audio') ? 'mp3' : 'mp4';
            const output = args[args.indexOf('-o') + 1].replace('%(ext)s', extension);
            fs.writeFileSync(output, 'finished');
            setImmediate(() => callback(null, output + '\n', ''));
        });
        const outputs = await Promise.all([service.downloadVideo('https://youtu.be/123'), service.downloadVideo('https://youtu.be/123'), service.downloadAudio('https://youtu.be/123')]);
        expect(new Set(outputs).size).toBe(3);
        expect(outputs.every((file) => fs.existsSync(file))).toBe(true);
        for (const call of mockExecFile.mock.calls) {
            expect(call[1]).toEqual(expect.arrayContaining(['--no-playlist', '--print', 'after_move:filepath']));
            expect(call[2]).toMatchObject({ timeout: 540000 });
        }
    });

    it('gives yt-dlp the address that was checked, not the text of the client', async () => {
        // For a browser the host is youtube.com; yt-dlp would ask 127.0.0.1.
        const url = String.raw`http://youtube.com\@127.0.0.1:8099/x.mp4`;
        mockExecFile.mockImplementation((_file: string, _args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) =>
            setImmediate(() => callback(new Error('stop'), '', '')));
        await expect(service.getInfo(url)).rejects.toMatchObject({ statusCode: 500 });
        await expect(service.downloadVideo(url)).rejects.toMatchObject({ statusCode: 500 });
        await expect(service.downloadAudio(url)).rejects.toMatchObject({ statusCode: 500 });
        const addresses = mockExecFile.mock.calls.map((call) => (call[1] as string[]).at(-1));
        expect(addresses).toEqual(Array(3).fill('http://youtube.com/@127.0.0.1:8099/x.mp4'));
    });

    it('refuses text that is no address before starting yt-dlp', async () => {
        await expect(service.getInfo('youtube.com')).rejects.toMatchObject({ statusCode: 400 });
        await expect(service.downloadVideo('youtube.com')).rejects.toMatchObject({ statusCode: 400 });
        await expect(service.downloadAudio('youtube.com')).rejects.toMatchObject({ statusCode: 400 });
        expect(mockExecFile).not.toHaveBeenCalled();
    });

    it('removes partial output after a failed download', async () => {
        fs.writeFileSync(path.join(directory, 'unrelated.mp4'), 'keep');
        mockExecFile.mockImplementation((_file: string, args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) => {
            const output = args[args.indexOf('-o') + 1].replace('%(ext)s', 'mp4.part');
            fs.writeFileSync(output, 'partial');
            callback(new Error('network failure'), '', '');
        });
        await expect(service.downloadVideo('https://youtu.be/123')).rejects.toMatchObject({ statusCode: 500 });
        expect(fs.readdirSync(directory)).toEqual(['unrelated.mp4']);
    });

    it('does not return a progress-log path to an unfinished intermediate file', async () => {
        mockExecFile.mockImplementation((_file: string, _args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) => {
            callback(null, 'Destination: /tmp/intermediate.webm\n', '');
        });
        await expect(service.downloadAudio('https://youtu.be/123')).rejects.toMatchObject({ statusCode: 500 });
    });

    it.each(['video', 'audio'] as const)('records safe output diagnostics before cleanup for %s', async (format) => {
        const log = jest.spyOn(logger, 'error');
        const stderr = 'WARNING: File is larger than max-filesize; skipping\nAuthorization: Bearer private-secret\nCookie: session=private-secret\nhttps://example.com/video?token=private-secret\n';
        mockExecFile.mockImplementation((_file: string, args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) => {
            const output = args[args.indexOf('-o') + 1].replace('%(ext)s', 'mp4.part');
            fs.writeFileSync(output, 'partial');
            fs.writeFileSync(output.replace('.mp4.part', '.webm'), 'alternate output');
            callback(null, '', stderr);
        });
        const download = format === 'video' ? service.downloadVideo.bind(service) : service.downloadAudio.bind(service);
        await expect(download('https://youtu.be/123')).rejects.toMatchObject({ statusCode: 500, message: 'Failed to download media.' });
        expect(log).toHaveBeenCalledWith('YTDL download failed', expect.objectContaining({
            format, reason: 'output_missing', outputState: 'empty_stdout',
            expectedFileExists: false, reportedPathMatches: false, directoryReadable: true,
            partialFiles: 1, otherOutputFiles: 1, stdoutBytes: 0, stderrBytes: Buffer.byteLength(stderr),
            stdoutLines: 0, stderrLines: 4, stdoutSummary: 'none', stderrSummary: 'size_limit,skipped,warning',
        }));
        expect(JSON.stringify(log.mock.calls)).not.toMatch(/private-secret|Authorization|Cookie|example\.com|youtube|youtu\.be/);
        expect(fs.readdirSync(directory)).toEqual([]);
    });

    it.each(['empty_stdout', 'path_mismatch', 'file_missing'] as const)('distinguishes %s without logging reported paths', async (outputState) => {
        const log = jest.spyOn(logger, 'error');
        mockExecFile.mockImplementation((_file: string, args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) => {
            const expected = args[args.indexOf('-o') + 1].replace('%(ext)s', 'mp4');
            if (outputState !== 'file_missing') fs.writeFileSync(expected, 'finished');
            const stdout = outputState === 'empty_stdout' ? '' : outputState === 'path_mismatch' ? '/private/token=private-secret.webm\n' : expected + '\n';
            callback(null, stdout, '');
        });
        await expect(service.downloadVideo('https://youtu.be/123')).rejects.toMatchObject({ statusCode: 500 });
        expect(log).toHaveBeenCalledWith('YTDL download failed', expect.objectContaining({
            reason: 'output_missing', outputState, expectedFileExists: outputState !== 'file_missing',
            reportedPathMatches: outputState === 'file_missing',
            reportedExtension: outputState === 'path_mismatch' ? '.webm' : outputState === 'file_missing' ? '.mp4' : 'unknown',
        }));
        expect(JSON.stringify(log.mock.calls)).not.toContain(directory);
        expect(JSON.stringify(log.mock.calls)).not.toMatch(/private|secret/);
        expect(fs.readdirSync(directory)).toEqual([]);
    });

    it('applies a default download budget and removes outputs exceeding the final size limit', async () => {
        mockExecFile.mockImplementation((_file: string, args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) => {
            const output = args[args.indexOf('-o') + 1].replace('%(ext)s', 'mp3');
            fs.writeFileSync(output, 'too large');
            callback(null, output + '\n', '');
        });
        const output = await service.downloadAudio('https://youtu.be/123');
        expect(mockExecFile.mock.calls[0][1]).toEqual(expect.arrayContaining(['--max-filesize', String(YOUTUBE_LIMITS.maxFileBytes)]));
        fs.unlinkSync(output);
        await expect(service.downloadAudio('https://youtu.be/123', { maxBytes: 4 })).rejects.toMatchObject({ statusCode: 413 });
        expect(fs.readdirSync(directory)).toEqual([]);
    });

    it('shares the process budget across instances and releases slots after extraction', async () => {
        const callbacks: Array<(error: Error | null, stdout: string, stderr: string) => void> = [];
        mockExecFile.mockImplementation((_file: string, _args: string[], _options: object, callback: typeof callbacks[number]) => {
            callbacks.push(callback);
        });
        const pending = Array.from({ length: YOUTUBE_LIMITS.concurrency }, () => new YoutubeService(directory).getInfo('https://youtu.be/123'));
        await expect(service.getInfo('https://youtu.be/123')).rejects.toMatchObject({ statusCode: 503 });
        expect(mockExecFile).toHaveBeenCalledTimes(YOUTUBE_LIMITS.concurrency);
        callbacks.forEach(callback => callback(null, JSON.stringify({ id: 'video123', formats: [] }), ''));
        await Promise.all(pending);
        const next = service.getInfo('https://youtu.be/123');
        callbacks.at(-1)!(null, JSON.stringify({ id: 'video123', formats: [] }), '');
        await expect(next).resolves.toMatchObject({ id: 'video123' });
    });

    it('retains process capacity until cancelled children actually close', async () => {
        const children: Array<EventEmitter & { exitCode: number | null; signalCode: string | null }> = [];
        const callbacks: Array<(error: Error | null, stdout: string, stderr: string) => void> = [];
        mockExecFile.mockImplementation((_file: string, _args: string[], _options: object, callback: typeof callbacks[number]) => {
            const child = Object.assign(new EventEmitter(), { exitCode: null, signalCode: null });
            children.push(child);
            callbacks.push(callback);
            return child;
        });
        const controller = new AbortController();
        const pending = Array.from({ length: YOUTUBE_LIMITS.concurrency }, () => service.getInfo('https://youtu.be/123', controller.signal));
        const results = Promise.allSettled(pending);
        controller.abort();
        callbacks.forEach(callback => callback(new Error('Aborted'), '', ''));
        await new Promise<void>(resolve => setImmediate(resolve));
        await expect(service.getInfo('https://youtu.be/123')).rejects.toMatchObject({ statusCode: 503 });
        for (const child of children) {
            child.signalCode = 'SIGKILL';
            child.emit('close');
        }
        expect((await results).every(result => result.status === 'rejected')).toBe(true);
    });

    it.each([
        ['ERROR: HTTP Error 403: Forbidden https://example.com?token=secret', 'upstream_http_error', 403],
        ["ERROR: Sign in to confirm you're not a bot", 'youtube_verification_required', undefined],
        ['ERROR: YoutubeCoverSource postprocessor could not be loaded', 'cover_plugin_failed', undefined],
        ['ERROR: Connection timed out', 'network_timeout', undefined],
        ['ERROR: Requested format is not available', 'format_unavailable', undefined],
        ['ERROR: Failed to download thumbnail', 'cover_failed', undefined],
        ['ERROR: ffmpeg exited with code 1', 'postprocessing_failed', undefined],
        ['', 'extractor_failed', undefined],
        ['private stderr with token=secret', 'extractor_failed', undefined],
    ])('logs safe diagnostics for %s without exposing source credentials', async (stderr, reason, upstreamStatus) => {
        const log = jest.spyOn(logger, 'error');
        try {
            mockExecFile.mockImplementation((_file: string, _args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) => {
                callback(new Error('Command failed: --cookies /private/cookies.txt --use-postprocessor YoutubeCoverSource:when=pre_process https://example.com?token=secret'), '', stderr);
            });
            await expect(service.downloadAudio('https://youtu.be/123')).rejects.toMatchObject({ statusCode: 500 });
            expect(log).toHaveBeenCalledWith('YTDL download failed', { format: 'audio', reason, ...(upstreamStatus ? { upstreamStatus } : {}) });
            expect(JSON.stringify(log.mock.calls)).not.toMatch(/private|secret|cookies|example\.com/);
        } finally { log.mockRestore(); }
    });

    it('does not expose command arguments, cookie paths, or extractor stderr on failures', async () => {
        mockExecFile.mockImplementation((_file: string, _args: string[], _options: object, callback: (error: Error | null, stdout: string, stderr: string) => void) => {
            callback(new Error('Command failed: --cookies /private/cookies.txt https://example.com?token=secret'), '', 'private stderr');
        });
        for (const run of [() => service.getInfo('https://youtu.be/123'), () => service.search('test'), () => service.downloadAudio('https://youtu.be/123')]) {
            await expect(run()).rejects.toMatchObject({ statusCode: 500, message: expect.not.stringMatching(/private|secret|cookies|stderr/) });
        }
    });
});

describe('YouTube quality uses the short side of the frame', () => {
    it('labels vertical and landscape formats by their smaller dimension', () => {
        expect(videoQualityLabel({ width: 360, height: 640 })).toBe('360p');
        expect(videoQualityLabel({ width: 1280, height: 720 })).toBe('720p');
        // Width is not always reported; fall back to height.
        expect(videoQualityLabel({ height: 480 })).toBe('480p');
        expect(videoQualityLabel({ width: 640 })).toBeUndefined();
    });

    it('lists Shorts qualities as 360p/720p instead of their pixel heights', async () => {
        mockExecFile.mockImplementation((_file: string, _args: string[], _options: object,
            callback: (error: Error | null, stdout: string, stderr: string) => void) => {
            callback(null, JSON.stringify({ id: 'short1', formats: [
                { ext: 'mp4', width: 144, height: 256 },
                { ext: 'mp4', width: 360, height: 640 },
                { ext: 'mp4', width: 720, height: 1280 },
                { ext: 'webm', width: 1080, height: 1920 },
            ] }), '');
        });
        const info = await new YoutubeService().getInfo('https://youtube.com/shorts/short1');
        expect(info.videos).toEqual(['144p', '360p', '720p']);
    });

    it('limits by resolution sort rather than a height filter', () => {
        expect(buildVideoSelection()).toEqual(['-f', '18/bv*+ba/b', '-S', 'res:360,vcodec:h264,ext:mp4:m4a']);
        expect(buildVideoSelection('360p')).toEqual(['-f', '18/bv*+ba/b', '-S', 'res:360,vcodec:h264,ext:mp4:m4a']);
        expect(buildVideoSelection('720p')).toEqual(['-f', 'bv*+ba/b', '-S', 'res:720,vcodec:h264,ext:mp4:m4a']);
        expect(buildVideoSelection('1080')).toEqual(['-f', 'bv*+ba/b', '-S', 'res:1080,vcodec:h264,ext:mp4:m4a']);
        // Unusable input falls back to the default instead of reaching yt-dlp.
        expect(buildVideoSelection('abc')).toEqual(buildVideoSelection());
        expect(buildVideoSelection('-5p')).toEqual(buildVideoSelection());
    });
});
