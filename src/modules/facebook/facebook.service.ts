import { config } from '../../config/default';
import logger from '../../utils/logger';
import { execFile } from 'child_process';
import util from 'util';
import { getMediaSize, bytesToSize } from '../../utils/mediaSize';
import { AppError } from '../../utils/AppError';
import { FacebookImage, FacebookVideoInfo, FacebookVideo } from './facebook.types';
import { facebookCdnUrl, FacebookPost, isFacebookPost, readFacebookPost } from './facebook.page';
import { getPublicPage } from '../../utils/http';
import { scraperProcesses } from '../../utils/scraperProcesses';
import { homeHelperConfigured, homeHelperRequest } from '../../utils/homeHelper';
import { childEnv } from '../../utils/childEnv';

const execFilePromise = util.promisify(execFile);
const allowedFacebookHosts = ['facebook.com', 'fb.watch', 'fb.gg'] as const;
// yt-dlp's wording for videos Facebook only shows to a logged-in (or age-verified) viewer.
const FACEBOOK_LOGIN_REQUIRED = /age-restricted|requires authentication|only available for registered users|login required|you must log in/i;
// yt-dlp found no video in the post. For a visitor that proves nothing: a
// hidden shared post looks the same. For a logged-in viewer it is the answer,
// unless yt-dlp adds the "without being logged-in" hint (the login has expired).
const FACEBOOK_NO_VIDEO = /No video (?:formats )?found/i;
const FACEBOOK_SEEN_AS_VISITOR = /without being logged-in/i;
const loginOnly = () =>
  new AppError('Video ini dibatasi umur atau privat di Facebook, jadi tidak bisa diunduh.', 403);
const nothingFound = () =>
  new AppError('Tidak ada video atau foto yang bisa diunduh di postingan ini.', 404);
const maybeHidden = () =>
  new AppError('Video atau foto tidak ditemukan. Postingan ini mungkin hanya bisa dilihat setelah login.', 404);
// A post can need two or three pages before the helper is asked.
const PAGE_TIMEOUT_MS = 8_000;
// Covers the helper's own limits (4 s queue + 16 s yt-dlp + reading the page) and, with the
// anonymous attempt before it, still answers within Heroku's 30 s.
const HOME_LOOKUP_TIMEOUT_MS = 22_000;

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

// Facebook sends data-center visitors to its login page, which keeps the
// address they asked for in `next`.
function withoutLoginPage(url: URL): URL {
  const next = /^\/login(?:\.php)?\/?$/i.test(url.pathname) && url.searchParams.get('next');
  if (!next) return url;
  try {
    return new URL(next);
  } catch {
    throw new AppError('Facebook share URL led to a login page without a post.', 502);
  }
}

function pageThumbnail(html: string): string {
  const thumbnail = html.match(/<meta[^>]+property="og:image"[^>]+content="([^"]+)"/i)?.[1];
  return thumbnail ? thumbnail.replace(/&amp;/g, '&') : '';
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
  // Only the home helper adds these.
  images?: FacebookImage[];
  photoCount?: number;
}

export class FacebookService {
  /** Opens a page as a visitor; returns the address it really stands for. */
  private async openPage(url: string): Promise<{ address: string; html: string }> {
    const response = await getPublicPage<string>(url, allowedFacebookHosts, {
      headers: { 'User-Agent': 'Mozilla/5.0', Accept: 'text/html,application/xhtml+xml' },
      responseType: 'text',
      timeout: PAGE_TIMEOUT_MS,
    });
    const final = new URL(response.config.url || url);
    const target = withoutLoginPage(final);
    const allowed = ['http:', 'https:'].includes(target.protocol) && allowedFacebookHosts.some(
      (host) =>
        target.hostname.toLowerCase() === host || target.hostname.toLowerCase().endsWith(`.${host}`),
    );
    if (!allowed) throw new AppError('Facebook URL redirected to an unsupported host.', 502);
    return {
      address: target.toString(),
      // The login page says nothing about the post behind it.
      html: target === final && typeof response.data === 'string' ? response.data : '',
    };
  }

  private async withSizes(links: { quality: string; url: string }[]): Promise<FacebookVideo[]> {
    return Promise.all(
      links.map(async (link) => {
        const size = await getMediaSize(link.url);
        return { quality: link.quality, url: link.url, size, fSize: bytesToSize(size) };
      }),
    );
  }

  /** Public reels and videos embed progressive MP4 links in the page itself. */
  private async getVideoInfoFromPage(html: string): Promise<FacebookVideoInfo> {
    const links = extractFacebookPageVideos(html);
    if (!links.length) throw new AppError('No downloadable Facebook video found.', 404);
    return { thumbnail: pageThumbnail(html), videos: await this.withSizes(links), images: [], photoCount: 0 };
  }

  /**
   * Posts and photos: read the public page, and ask the home helper only for
   * what a visitor cannot see. Whatever was readable is still returned when
   * the helper cannot add to it.
   */
  private async getPost(address: string, html: string): Promise<FacebookVideoInfo> {
    const post = readFacebookPost(html, address);
    let complete = post.complete;
    if (post.photoPage) {
      try {
        const full = readFacebookPost((await this.openPage(post.photoPage)).html, post.photoPage).images[0];
        if (full && full.width >= post.images[0].width) {
          post.images = [full];
          complete = true;
        }
      } catch (error) {
        logger.warn('Facebook photo page failed; keeping the small photo', {
          error: error instanceof Error ? error.message : 'Unknown error',
        });
      }
    }
    if (complete) return this.fromPost(post, html);
    try {
      return await this.toInfo(await this.dumpFromHome(address, maybeHidden()));
    } catch (error) {
      if (post.videos.length || post.images.length) return this.fromPost(post, html);
      throw error;
    }
  }

  private async fromPost(post: FacebookPost, html: string): Promise<FacebookVideoInfo> {
    return {
      thumbnail: post.images[0]?.url ?? pageThumbnail(html),
      videos: await this.withSizes(post.videos),
      images: post.images,
      photoCount: post.photoCount,
    };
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
        { timeout: 90000, maxBuffer: 10 * 1024 * 1024, env: childEnv() },
      ));
      const stdout = typeof run === 'string' ? run : run.stdout;
      return JSON.parse(stdout) as FacebookYtDlpDump;
    } catch (error) {
      const stderr = String((error as { stderr?: unknown })?.stderr ?? '');
      if (FACEBOOK_LOGIN_REQUIRED.test(stderr)) return this.dumpFromHome(url, loginOnly());
      if (FACEBOOK_NO_VIDEO.test(stderr)) return this.dumpFromHome(url, maybeHidden());
      throw error;
    }
  }

  /**
   * The home helper repeats the lookup with a logged-in Facebook account. Its
   * cookies never leave the house; only the video links come back. Throws
   * `unresolved` when the helper cannot settle what the visitor saw.
   */
  private async dumpFromHome(url: string, unresolved: AppError): Promise<FacebookYtDlpDump> {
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
        const detail = reply.detail ?? '';
        if (FACEBOOK_NO_VIDEO.test(detail) && !FACEBOOK_SEEN_AS_VISITOR.test(detail)) throw nothingFound();
        logger.warn('Facebook home lookup failed', {
          status: response.status, error: reply.error, detail: reply.detail,
        });
      } catch (error) {
        if (error instanceof AppError) throw error;
        // The original error may carry the helper's token; never log it.
        logger.warn('Facebook home lookup failed', { error: 'request_failed' });
      }
    }
    throw unresolved;
  }

  private async toInfo(data: FacebookYtDlpDump): Promise<FacebookVideoInfo> {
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
    const images = (Array.isArray(data?.images) ? data.images : []).filter((image) => facebookCdnUrl(image?.url));
    if (!unique.length && !images.length) throw nothingFound();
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
    return {
      thumbnail: typeof data.thumbnail === 'string' ? data.thumbnail : '',
      videos,
      images,
      photoCount: Math.max(images.length, Number(data.photoCount) || 0),
    };
  }

  private async getVideoInfoFromYtDlp(url: string): Promise<FacebookVideoInfo> {
    try {
      return await this.toInfo(await this.dumpAnonymously(url));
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
      const { hostname, protocol, href } = new URL(url);
      // yt-dlp finds another host than URL in some texts, so it only gets the form that is checked here.
      url = href;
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

    let page = { address: url, html: '' };
    try {
      page = await this.openPage(url);
      // From a data center Facebook often answers a share link with its login page.
      if (!page.html && page.address !== url) page = await this.openPage(page.address);
    } catch (error) {
      logger.warn('Could not open the Facebook page', {
        error: error instanceof Error ? error.message : 'Unknown error',
      });
    }
    // A redirect can lose the number of a removed or restricted reel; keep such links as given.
    if (/\/(?:reel|videos)\/|[?&]v=\d/.test(url)) page.address = url;
    if (isFacebookPost(page.address)) return this.getPost(page.address, page.html);

    try {
      return await this.getVideoInfoFromPage(page.html);
    } catch (error) {
      logger.warn('Facebook page extractor failed; trying yt-dlp', {
        error: error instanceof Error ? error.message : 'Unknown error',
      });
      return this.getVideoInfoFromYtDlp(page.address);
    }
  }
}
