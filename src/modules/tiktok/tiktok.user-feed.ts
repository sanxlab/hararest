import { execFile } from 'child_process';
import util from 'util';
import { config } from '../../config/default';
import { AppError } from '../../utils/AppError';
import { getPublicPage } from '../../utils/http';
import logger from '../../utils/logger';
import { scraperProcesses } from '../../utils/scraperProcesses';
import { childEnv } from '../../utils/childEnv';
import type { TiktokAuthor, TiktokDownload, TiktokUserFeed } from './tiktok.types';

const execFilePromise = util.promisify(execFile);

const PAGE_SIZE = 15;
// yt-dlp walks every earlier page again to reach a later one.
const MAX_OFFSET = 150;
// Together they stay below Heroku's 30 s limit for one request. The embed page
// may be read twice; it normally answers within a second.
const EMBED_TIMEOUT_MS = 3_000;
const QUEUE_WAIT_MS = 5_000;
const LIST_TIMEOUT_MS = 16_000;

const FIELDS = [
  'id', 'title', 'description', 'duration', 'timestamp', 'view_count', 'repost_count', 'comment_count',
  'track', 'artists', 'uploader', 'uploader_id', 'channel', 'thumbnails',
].join(',');

interface EmbedVideo {
  id?: unknown;
  desc?: unknown;
  coverUrl?: unknown;
  playCount?: unknown;
  privateItem?: unknown;
}

interface EmbedPage {
  userInfo?: { id?: unknown; uniqueId?: unknown; nickname?: unknown; avatarThumbUrl?: unknown };
  videoList: (EmbedVideo | null)[];
}

interface ListedVideo {
  id: string;
  title?: unknown;
  description?: unknown;
  duration?: unknown;
  timestamp?: unknown;
  view_count?: unknown;
  repost_count?: unknown;
  comment_count?: unknown;
  track?: unknown;
  artists?: unknown;
  uploader?: unknown;
  uploader_id?: unknown;
  channel?: unknown;
  thumbnails?: { id?: unknown; url?: unknown }[];
}

const text = (value: unknown): string => (typeof value === 'string' ? value : '');
const count = (value: unknown): number => (typeof value === 'number' && Number.isFinite(value) ? Math.round(value) : 0);
const isPostId = (value: unknown): value is string => typeof value === 'string' && /^\d+$/.test(value);

/** A list entry. Media links are left out: /api/tiktok/download resolves those per post. */
function post(id: string, author: TiktokAuthor, details: Partial<TiktokDownload>): TiktokDownload {
  return {
    id, region: '', title: '', cover: '', duration: 0, size: 0, video: null, images: null, music: '',
    musicInfo: { id: '', name: '', cover: '', author: '', duration: 0 },
    played: 0, comments: 0, share: 0, download: 0, uploaded: 0, author,
    ...details,
  };
}

/**
 * Reads TikTok's public embed page. It settles whether the account exists and
 * carries about ten recent posts, without their duration. Undefined means the
 * page could not be read, which says nothing about the account.
 */
async function readEmbed(username: string): Promise<EmbedPage | undefined> {
  try {
    const { data } = await getPublicPage<string>(`https://www.tiktok.com/embed/@${username}`, ['tiktok.com'], {
      timeout: EMBED_TIMEOUT_MS, responseType: 'text',
    });
    const state = /<script[^>]+id="__FRONTITY_CONNECT_STATE__"[^>]*>([\s\S]*?)<\/script>/.exec(String(data))?.[1];
    if (!state) throw new Error('The page has no account data.');
    const pages = (JSON.parse(state) as { source?: { data?: Record<string, EmbedPage | undefined> } }).source?.data ?? {};
    const page = Object.values(pages).find((item) => Array.isArray(item?.videoList));
    if (!page) throw new Error('The page has no video list.');
    return page;
  } catch (error) {
    const status = (error as { response?: { status?: number } }).response?.status;
    if (status === 400 || status === 404) throw new AppError('Akun TikTok tidak ditemukan atau bersifat privat.', 404);
    logger.warn('TikTok embed page could not be read', { status, error: error instanceof Error ? error.message : undefined });
    return undefined;
  }
}

function parseLines(stdout: unknown): ListedVideo[] {
  return String(stdout ?? '').split('\n').flatMap((line) => {
    try {
      const video = JSON.parse(line) as ListedVideo | null;
      return isPostId(video?.id) ? [video] : [];
    } catch {
      return []; // Blank, or cut short when the process was stopped.
    }
  });
}

/**
 * Lists one page, plus one post to learn whether another page follows. Posts
 * are printed as they are found, so a run that fails halfway still counts.
 */
async function listWithYtDlp(username: string, offset: number): Promise<{ videos: ListedVideo[]; failure?: AppError }> {
  try {
    const { stdout } = await scraperProcesses.run(() => execFilePromise(config.youtube.binPath, [
      '--ignore-config', '--flat-playlist', '--lazy-playlist',
      '--playlist-items', `${offset + 1}:${offset + PAGE_SIZE + 1}`,
      '--socket-timeout', '8', '--print', `%(.{${FIELDS}})j`,
      '--', `https://www.tiktok.com/@${username}`,
    ], { timeout: LIST_TIMEOUT_MS, killSignal: 'SIGKILL', maxBuffer: 4 * 1024 * 1024, env: childEnv() }), QUEUE_WAIT_MS);
    return { videos: parseLines(stdout) };
  } catch (error) {
    if (error instanceof AppError) return { videos: [], failure: error };
    const { stdout, stderr, message, killed } = error as Error & { stdout?: unknown; stderr?: unknown; killed?: boolean };
    const videos = parseLines(stdout);
    logger.warn('yt-dlp could not list a TikTok account', {
      listed: videos.length, timedOut: killed === true, detail: String(stderr || message).trim().split('\n').pop()?.slice(0, 300),
    });
    return { videos, failure: new AppError('Daftar video TikTok sedang tidak bisa diambil. Coba lagi nanti.', 502) };
  }
}

function fromEmbed({ userInfo, videoList }: EmbedPage, username: string): TiktokDownload[] {
  const author = {
    id: text(userInfo?.id), username: text(userInfo?.uniqueId) || username,
    nickname: text(userInfo?.nickname), avatar: text(userInfo?.avatarThumbUrl),
  };
  return videoList.flatMap((video) => (
    isPostId(video?.id) && video.privateItem !== true
      ? [post(video.id, author, { title: text(video.desc), cover: text(video.coverUrl), played: count(video.playCount) })]
      : []));
}

function fromYtDlp(video: ListedVideo, username: string, avatar: string): TiktokDownload {
  const covers = Array.isArray(video.thumbnails) ? video.thumbnails : [];
  const artists = Array.isArray(video.artists) ? video.artists.filter((artist) => typeof artist === 'string') : [];
  const author = {
    id: text(video.uploader_id), username: text(video.uploader) || username, nickname: text(video.channel), avatar,
  };
  return post(video.id, author, {
    title: text(video.description) || text(video.title),
    cover: text((covers.find((image) => image?.id === 'cover') ?? covers[0])?.url),
    duration: count(video.duration),
    musicInfo: { id: '', name: text(video.track), cover: '', author: artists.join(', '), duration: 0 },
    played: count(video.view_count),
    comments: count(video.comment_count),
    share: count(video.repost_count),
    uploaded: count(video.timestamp),
  });
}

/** The latest posts of a public account, 15 per page; the cursor is the number of posts to skip. */
export async function tiktokUserFeed(username: string, cursor?: string): Promise<TiktokUserFeed> {
  // Usernames ignore case, but TikTok only finds the lower-case form.
  const name = username.trim().replace(/^@/, '').toLowerCase();
  if (!/^[a-z0-9_.]{1,24}$/.test(name)) throw new AppError('Username TikTok tidak valid.', 400);
  const offset = Number(cursor ?? 0);
  if ((cursor !== undefined && !/^\d{1,3}$/.test(cursor)) || offset > MAX_OFFSET) {
    throw new AppError('Cursor TikTok tidak valid.', 400);
  }

  let embed = await readEmbed(name);
  if (embed && !embed.videoList.length) return { lists: [], nextId: '', next: false };

  const { videos, failure } = await listWithYtDlp(name, offset);
  if (!videos.length) {
    // TikTok refuses the embed page now and then, and nothing else tells a missing
    // account from a failed listing. So ask once more before giving up.
    if (failure && !embed) embed = await readEmbed(name);
    if (embed && offset === 0) return { lists: fromEmbed(embed, name), nextId: '', next: false };
    if (failure) throw failure;
  }

  const avatar = text(embed?.userInfo?.avatarThumbUrl);
  const lists = videos.slice(0, PAGE_SIZE).map((video) => fromYtDlp(video, name, avatar));
  const nextOffset = offset + lists.length;
  // A run that stopped halfway may have left posts behind.
  const more = videos.length > PAGE_SIZE || (failure !== undefined && videos.length > 0);
  const next = more && nextOffset <= MAX_OFFSET;
  return { lists, nextId: next ? String(nextOffset) : '', next };
}
