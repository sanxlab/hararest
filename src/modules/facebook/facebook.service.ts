import { config } from '../../config/default';
import logger from '../../utils/logger';
import { execFile } from 'child_process';
import util from 'util';
import { getMediaSize, bytesToSize } from '../../utils/mediaSize';
import { AppError } from '../../utils/AppError';
import { FacebookVideoInfo, FacebookVideo } from './facebook.types';
import { getPublicPage } from '../../utils/http';
import { scraperProcesses } from '../../utils/scraperProcesses';
import { homeHelperConfigured, homeHelperRequest } from '../../utils/homeHelper';

const execFilePromise = util.promisify(execFile);
const allowedFacebookHosts = ['facebook.com', 'fb.watch', 'fb.gg'] as const;
// yt-dlp's wording for videos Facebook only shows to a logged-in (or age-verified) viewer.
const FACEBOOK_LOGIN_REQUIRED = /age-restricted|requires authentication|only available for registered users|login required|you must log in/i;
// Covers the helper's own limits (4 s queue + 16 s yt-dlp) and, with the
// anonymous attempt before it, still answers within Heroku's 30 s.
const HOME_LOOKUP_TIMEOUT_MS = 21_000;

export function normalizeFacebookInput(raw: string): string {
  let value = raw.trim();
  const markdown = value.match(/^\[[^\]]*\]\((https?:\/\/[^\s)]+)\)$/i);
  if (markdown) value = markdown[1];
  if (value.startsWith('<') && value.endsWith('>')) value = value.slice(1, -1).trim();
  if (value.startsWith('`') && value.endsWith('`')) value = value.slice(1, -1).trim();
  return value;
}

/**
 * Reads the progressive (audio+video) MP4 links Facebook embeds in a public
 * post page. Only https links on Facebook's CDN are accepted, HD first.
 */
export function extractFacebookPageVideos(html: string): { quality: string; url: string }[] {
  const found: { quality: string; url: string }[] = [];
  for (const [key, quality] of [
    ['browser_native_hd_url', 'hd'],
    ['browser_native_sd_url', 'sd'],
  ] as const) {
    const match = html.match(new RegExp(`"${key}":"((?:[^"\\\\]|\\\\.)*)"`));
    if (!match) continue;
    try {
      const link = new URL(JSON.parse(`"${match[1]}"`) as string);
      const host = link.hostname.toLowerCase();
      if (link.protocol !== 'https:' || !host.endsWith('.fbcdn.net')) continue;
      if (!found.some((item) => item.url === link.toString())) {
        found.push({ quality, url: link.toString() });
      }
    } catch {
      // Ignore a malformed link and keep any other quality.
    }
  }
  return found;
}

interface FacebookYtDlpFormat {
  url?: string;
  ext?: string;
  format_id?: string;
  height?: number;
  acodec?: string;
  vcodec?: string;
  filesize?: number;
}

interface FacebookYtDlpDump {
  thumbnail?: string | null;
  formats?: FacebookYtDlpFormat[];
}

export class FacebookService {
  private async resolveShareUrl(url: string): Promise<string> {
    const target = new URL(url);
    if (!target.pathname.toLowerCase().startsWith('/share/')) return url;

    const response = await getPublicPage<string>(url, allowedFacebookHosts, {
      headers: { 'User-Agent': 'Mozilla/5.0', Accept: 'text/html,application/xhtml+xml' },
      responseType: 'text',
    });
    const resolved = response.config.url || url;
    const finalUrl = new URL(resolved);
    const allowed = allowedFacebookHosts.some(
      (host) =>
        finalUrl.hostname.toLowerCase() === host ||
        finalUrl.hostname.toLowerCase().endsWith(`.${host}`),
    );
    if (!allowed) throw new AppError('Facebook share URL redirected to an unsupported host.', 502);
    return finalUrl.toString();
  }

  /**
   * Public posts embed progressive MP4 links in the page itself. This covers
   * /posts/ and /share/ links that yt-dlp cannot parse.
   */
  private async getVideoInfoFromPage(url: string): Promise<FacebookVideoInfo> {
    const response = await getPublicPage<string>(url, allowedFacebookHosts, {
      headers: { 'User-Agent': 'Mozilla/5.0', Accept: 'text/html,application/xhtml+xml' },
      responseType: 'text',
    });
    const html = typeof response.data === 'string' ? response.data : '';
    const links = extractFacebookPageVideos(html);
    if (!links.length) throw new AppError('No downloadable Facebook video found.', 404);
    const videos: FacebookVideo[] = await Promise.all(
      links.map(async (link) => {
        const size = await getMediaSize(link.url);
        return { quality: link.quality, url: link.url, size, fSize: bytesToSize(size) };
      }),
    );
    const thumbnail = html.match(/<meta[^>]+property="og:image"[^>]+content="([^"]+)"/i)?.[1];
    return { thumbnail: thumbnail ? thumbnail.replace(/&amp;/g, '&') : '', videos };
  }

  // Anonymous lookup on this server; no account is involved.
  private async dumpAnonymously(url: string): Promise<FacebookYtDlpDump> {
    try {
      const run = await scraperProcesses.run(() => execFilePromise(
        config.youtube.binPath,
        [
          '--ignore-config',
          '--no-playlist',
          '--skip-download',
          '--socket-timeout',
          '15',
          '--retries',
          '1',
          '--dump-single-json',
          '--',
          url,
        ],
        { timeout: 90000, maxBuffer: 10 * 1024 * 1024 },
      ));
      const stdout = typeof run === 'string' ? run : run.stdout;
      return JSON.parse(stdout) as FacebookYtDlpDump;
    } catch (error) {
      const stderr = String((error as { stderr?: unknown })?.stderr ?? '');
      if (FACEBOOK_LOGIN_REQUIRED.test(stderr)) return this.dumpFromHome(url);
      throw error;
    }
  }

  /**
   * The home helper repeats the lookup with a logged-in Facebook account. Its
   * cookies never leave the house; only the video links come back.
   */
  private async dumpFromHome(url: string): Promise<FacebookYtDlpDump> {
    if (homeHelperConfigured()) {
      try {
        const response = await homeHelperRequest('POST', '/facebook', {
          body: Buffer.from(JSON.stringify({ url: url.replace(/^http:/i, 'https:') })),
          headers: { 'Content-Type': 'application/json' },
          timeout: HOME_LOOKUP_TIMEOUT_MS,
          maxBytes: 1024 * 1024,
        });
        const reply = JSON.parse(response.data) as FacebookYtDlpDump & { error?: string; detail?: string };
        if (response.status === 200) return reply;
        if (response.status === 429) {
          throw new AppError('Server sedang memproses banyak permintaan. Coba lagi sebentar lagi.', 503);
        }
        logger.warn('Facebook home lookup failed', {
          status: response.status, error: reply.error, detail: reply.detail,
        });
      } catch (error) {
        if (error instanceof AppError) throw error;
        // The original error may carry the helper's token; never log it.
        logger.warn('Facebook home lookup failed', { error: 'request_failed' });
      }
    }
    throw new AppError('Video ini dibatasi umur atau privat di Facebook, jadi tidak bisa diunduh.', 403);
  }

  private async getVideoInfoFromYtDlp(url: string): Promise<FacebookVideoInfo> {
    try {
      const data = await this.dumpAnonymously(url);
      // DASH-only video/audio URLs cannot be played as a single downloaded file.
      const formats = Array.isArray(data?.formats)
        ? data.formats.filter(
            (format) =>
              format &&
              typeof format.url === 'string' &&
              /^https?:\/\//.test(format.url) &&
              format.ext === 'mp4' &&
              format.acodec !== 'none' &&
              format.vcodec !== 'none',
          )
        : [];
      const unique = formats.filter(
        (format, index) => formats.findIndex((item) => item.url === format.url) === index,
      );
      if (!unique.length) throw new AppError('No downloadable Facebook video found.', 404);
      const videos = await Promise.all(
        unique.map(async (format) => {
          const size =
            Number.isSafeInteger(format.filesize) && (format.filesize || 0) > 0
              ? (format.filesize as number)
              : await getMediaSize(format.url as string);
          return {
            quality:
              format.format_id?.toLowerCase().includes('hd') || (format.height || 0) >= 720
                ? 'hd'
                : 'sd',
            url: format.url as string,
            size,
            fSize: bytesToSize(size),
          };
        }),
      );
      return { thumbnail: typeof data.thumbnail === 'string' ? data.thumbnail : '', videos };
    } catch (error) {
      if (error instanceof AppError) throw error;
      logger.warn('Facebook yt-dlp fallback failed', { error });
      throw new AppError('Facebook video could not be retrieved from either extractor.', 502);
    }
  }

  public async getVideoInfo(url: string): Promise<FacebookVideoInfo> {
    url = normalizeFacebookInput(url || '');
    if (!url) {
      throw new AppError('URL Required', 400);
    }

    try {
      const { hostname, protocol } = new URL(url);
      const normalizedHost = hostname.toLowerCase();
      const isAllowed = allowedFacebookHosts.some(
        (host) => normalizedHost === host || normalizedHost.endsWith(`.${host}`),
      );
      if ((protocol !== 'http:' && protocol !== 'https:') || !isAllowed) {
        throw new AppError('Invalid URL', 400);
      }
    } catch {
      throw new AppError('Invalid URL', 400);
    }

    let resolvedUrl = url;
    try {
      resolvedUrl = await this.resolveShareUrl(url);
    } catch (error) {
      logger.warn('Could not resolve Facebook share URL; trying original URL', {
        error: error instanceof Error ? error.message : 'Unknown error',
      });
    }

    try {
      return await this.getVideoInfoFromPage(resolvedUrl);
    } catch (error) {
      logger.warn('Facebook page extractor failed; trying yt-dlp', {
        error: error instanceof Error ? error.message : 'Unknown error',
      });
      return this.getVideoInfoFromYtDlp(resolvedUrl);
    }
  }
}
