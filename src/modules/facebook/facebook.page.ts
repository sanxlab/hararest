import { FacebookImage } from './facebook.types';

// Reads the JSON Facebook embeds in a post or photo page. Such a page also
// carries other posts, comments and suggested reels, so media is taken only
// from the post the link names. deploy/home-helper/server.py follows the same
// rules for the logged-in page; keep the two in step.

type Json = Record<string, unknown>;

export interface FacebookPost {
  videos: { quality: string; url: string }[];
  images: FacebookImage[];
  /** Photos in the post; the page itself shows five at most. */
  photoCount: number;
  /** Nothing is known to be missing. */
  complete: boolean;
}

const isObject = (value: unknown): value is Json =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

/** Yields every JSON object nested in value, in page order. */
function* walk(value: unknown): Generator<Json> {
  const pending = [value];
  while (pending.length) {
    const item = pending.pop();
    if (Array.isArray(item)) pending.push(...item.slice().reverse());
    else if (isObject(item)) {
      yield item;
      pending.push(...Object.values(item).reverse());
    }
  }
}

function readScripts(html: string): unknown[] {
  const scripts: unknown[] = [];
  for (const match of html.matchAll(/<script type="application\/json"[^>]*>([\s\S]*?)<\/script>/g)) {
    try {
      scripts.push(JSON.parse(match[1]));
    } catch {
      // Not JSON; other scripts still count.
    }
  }
  return scripts;
}

export function facebookCdnUrl(value: unknown): string | undefined {
  if (typeof value !== 'string') return undefined;
  try {
    const url = new URL(value);
    return url.protocol === 'https:' && url.hostname.endsWith('.fbcdn.net') ? url.toString() : undefined;
  } catch {
    return undefined;
  }
}

/** Posts, photos and unresolved share links, as opposed to reels and videos. */
export function isFacebookPost(address: string): boolean {
  return /^\/(?:story\.php|permalink\.php|photo(?:\.php)?)\/?$|\/(?:posts|permalink|photos|share)\//.test(
    new URL(address).pathname,
  );
}

function linkedPhoto(address: string): string | undefined {
  const url = new URL(address);
  if (!/^\/photo(?:\.php)?\/?$|\/photos\//.test(url.pathname)) return undefined;
  return url.searchParams.get('fbid') ?? url.pathname.match(/\d{6,}/g)?.at(-1);
}

function linkedPosts(address: string, scripts: unknown[]): Set<unknown> {
  const ids = new Set<unknown>(address.match(/\d{6,}/g) ?? []);
  if (address.includes('pfbid')) {
    // Such links hide the post number; the page names it as base64("S:_I<user>:<post>:<post>").
    for (const { storyID } of walk(scripts)) {
      if (typeof storyID !== 'string') continue;
      for (const id of Buffer.from(storyID, 'base64').toString().split(':').slice(2)) ids.add(id);
    }
  }
  return ids;
}

/** Largest version of every photo, by photo id and in page order. */
function readPhotos(items: unknown): Map<unknown, FacebookImage> {
  const photos = new Map<unknown, FacebookImage>();
  for (const item of walk(items)) {
    if (item.__typename !== 'Photo' || !item.id) continue;
    for (const field of ['viewer_image', 'photo_image', 'image']) {
      const image = item[field];
      const url = isObject(image) && facebookCdnUrl(image.uri);
      if (!isObject(image) || !url) continue;
      const width = Number(image.width) || 0;
      if (width > (photos.get(item.id)?.width ?? -1)) {
        photos.set(item.id, { url, width, height: Number(image.height) || 0 });
      }
    }
  }
  return photos;
}

/** Progressive links of every video by video id; HD first, null when it has none. */
function readVideos(items: unknown): Map<unknown, FacebookPost['videos']> {
  const videos = new Map<unknown, FacebookPost['videos']>();
  for (const item of walk(items)) {
    if (item.__typename !== 'Video' || !item.id) continue;
    if (videos.get(item.id)?.length) continue;
    const links: FacebookPost['videos'] = [];
    for (const [key, quality] of [['browser_native_hd_url', 'hd'], ['browser_native_sd_url', 'sd']]) {
      for (const part of walk(item)) {
        const url = facebookCdnUrl(part[key]);
        if (!url) continue;
        links.push({ quality, url });
        break;
      }
    }
    videos.set(item.id, links);
  }
  return videos;
}

export interface FacebookPostPage extends FacebookPost {
  /** Page with the full size of a photo the post shows only in a small one. */
  photoPage?: string;
}

export function readFacebookPost(html: string, address: string): FacebookPostPage {
  const scripts = readScripts(html);
  const photo = linkedPhoto(address);
  if (photo) {
    const image = readPhotos(scripts).get(photo);
    return { videos: [], images: image ? [image] : [], photoCount: image ? 1 : 0, complete: !!image };
  }

  const ids = linkedPosts(address, scripts);
  const parts: unknown[] = [];
  for (const story of walk(scripts)) {
    if (ids.has(story.post_id)) parts.push(story.attachments, story.attached_story);
  }
  const photos = readPhotos(parts);
  const videos = readVideos(parts);
  let photoCount = photos.size;
  for (const { all_subattachments: album } of walk(parts)) {
    if (isObject(album)) photoCount = Math.max(photoCount, (Number(album.count) || 0) - videos.size);
  }
  const single = photoCount === 1 && photos.size === 1;
  return {
    videos: [...videos.values()].flat(),
    images: [...photos.values()],
    photoCount,
    complete:
      photos.size + videos.size > 0 &&
      photos.size >= photoCount &&
      !single &&
      [...videos.values()].every((links) => links.length > 0),
    photoPage: single ? `https://www.facebook.com/photo/?fbid=${[...photos.keys()][0]}` : undefined,
  };
}
