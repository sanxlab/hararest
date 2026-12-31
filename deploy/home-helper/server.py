"""Private Hararest home helper: lyrics, YouTube cookies, Facebook, Instagram and Bilibili lookups.

Endpoints (all require ``Authorization: Bearer <HOME_HELPER_TOKEN>``):
  GET /health            -> {"ok": true, "cookies": bool}
  GET /lyrics/<videoId>  -> timed YouTube Music lyrics (JSON)
  GET /cookies           -> Netscape cookie file for yt-dlp (text/plain)
  PUT /cookies           -> save yt-dlp rotated cookies (requires matching If-Match ETag)
  POST /facebook         -> video and photo links for {"url": ...}, looked up with the
                            Facebook account whose cookies stay here (no endpoint returns them)
  POST /instagram        -> video and photo links of the public post {"url": ...}, looked up without an
                            account, because Instagram refuses Heroku; {"error": "not_a_post"} for a
                            share link that leads to something else
  POST /bilibili         -> what Bilibili answers to {"url": ..., "headers": {...}}, because it refuses
                            data centers; status and redirect are in Upstream-Status and Upstream-Location

Bind exclusively to the tailnet address. Never log credentials or content.
"""
import base64
import hashlib
import hmac
import http.cookiejar
import json
import os
import re
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
import zlib
from http.client import HTTPException
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urljoin, urlsplit

ROOT = Path(__file__).resolve().parent
TOKEN = os.environ['HOME_HELPER_TOKEN']
BIND = os.environ['HOME_HELPER_BIND']
COOKIE_PATH = Path(os.environ.get('HOME_HELPER_COOKIE_PATH') or ROOT / 'cookies.txt')
FACEBOOK_COOKIE_PATH = ROOT / 'facebook-cookies.txt'
YTDLP_PATH = ROOT / 'yt-dlp'
READER_PATH = Path(__file__).resolve()
MAX_COOKIE_BYTES = 48 * 1024
FACEBOOK_HOSTS = ('facebook.com', 'fb.watch', 'fb.gg')
FACEBOOK_USER_AGENT = ('Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) '
                       'Chrome/143.0.0.0 Safari/537.36')
MAX_PAGE_BYTES = 16 * 1024 * 1024
FACEBOOK_FORMAT_FIELDS = ('format_id', 'ext', 'url', 'height', 'vcodec', 'acodec', 'filesize')
# Heroku drops a request after 30 s; both limits together must stay below
# HOME_LOOKUP_TIMEOUT_MS in src/modules/facebook/facebook.service.ts.
FACEBOOK_WAIT = 4
FACEBOOK_TIMEOUT = 16
INSTAGRAM_HOSTS = ('instagram.com',)
INSTAGRAM_FORMAT_FIELDS = ('url', 'ext', 'protocol', 'container', 'width', 'height', 'vcodec', 'acodec', 'filesize')
# Together they must stay below homeTimeout in go/internal/instagram/home.go.
INSTAGRAM_WAIT = 1
INSTAGRAM_TIMEOUT = 14
INSTAGRAM_SHARE_TIMEOUT = 4  # Part of INSTAGRAM_TIMEOUT.
BILIBILI_HOSTS = ('bilibili.com',)
BILIBILI_HEADERS = ('Accept', 'Cookie', 'Referer', 'User-Agent')
MAX_BILIBILI_BYTES = 5 * 1024 * 1024
# Together they must stay below homeTimeout in go/internal/bilibili/home.go.
BILIBILI_WAIT = 1
BILIBILI_TIMEOUT = 5
BILIBILI_SLOTS = threading.BoundedSemaphore(4)
# Requests run in parallel threads, but each of the other kinds of work stays one at a time.
LYRICS_LOCK = threading.Lock()
COOKIES_LOCK = threading.Lock()
FACEBOOK_LOCK = threading.Lock()
INSTAGRAM_LOCK = threading.Lock()
if len(TOKEN) < 32:
    raise SystemExit('helper token too short')


def is_netscape_cookies(data):
    """Return True only when data is a complete Netscape cookie export."""
    if not data or len(data) > MAX_COOKIE_BYTES or b'\0' in data:
        return False
    try:
        text = data.decode('utf-8')
    except UnicodeDecodeError:
        return False
    if not re.match(r'# (?:Netscape )?HTTP Cookie File(?:\r?\n|$)', text):
        return False
    rows = [line for line in re.split(r'\r?\n', text)
            if line.strip() and (not line.startswith('#') or line.startswith('#HttpOnly_'))]
    return bool(rows) and all(len(line.split('\t')) == 7 for line in rows)


def has_youtube_login(data):
    """Return True when the jar holds an unexpired YouTube login cookie."""
    now = time.time()
    for line in re.split(r'\r?\n', data.decode('utf-8')):
        if line.startswith('#') and not line.startswith('#HttpOnly_'):
            continue
        fields = line.removeprefix('#HttpOnly_').split('\t')
        if len(fields) != 7:
            continue
        domain, _, _, _, expires, name, value = fields
        try:
            expiry = int(expires)
        except ValueError:
            continue
        if re.search(r'(?:^|\.)youtube\.com$', domain) and name == '__Secure-3PAPISID' and value and (expiry == 0 or expiry > now):
            return True
    return False


def read_cookies():
    """Return the cookie file bytes only when it is a complete Netscape export."""
    try:
        data = COOKIE_PATH.read_bytes()
    except OSError:
        return None
    return data if is_netscape_cookies(data) else None


def write_cookies_atomic(data):
    tmp = COOKIE_PATH.with_name(f'.{COOKIE_PATH.name}.{os.getpid()}.tmp')
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    try:
        with os.fdopen(fd, 'wb') as handle:
            handle.write(data)
        os.chmod(tmp, 0o600)
        os.replace(tmp, COOKIE_PATH)
    except BaseException:
        try:
            tmp.unlink(missing_ok=True)
        except OSError:
            pass
        raise


def read_facebook_cookies():
    """Return the Facebook jar only when it holds a login."""
    try:
        data = FACEBOOK_COOKIE_PATH.read_bytes()
    except OSError:
        return None
    if not is_netscape_cookies(data):
        return None
    rows = [line.removeprefix('#HttpOnly_').split('\t') for line in data.decode('utf-8').splitlines()]
    names = {row[5] for row in rows if len(row) == 7 and row[0].endswith('facebook.com') and row[6]}
    return data if {'c_user', 'xs'} <= names else None


def is_url_of(hosts, value):
    if not isinstance(value, str) or len(value) > 2048:
        return False
    try:
        url = urlsplit(value)
        host, port = url.hostname or '', url.port
    except ValueError:
        return False
    return (url.scheme == 'https' and port is None and '@' not in url.netloc
            and any(host == name or host.endswith('.' + name) for name in hosts))


def is_facebook_url(value):
    return is_url_of(FACEBOOK_HOSTS, value)


class LookupFailed(Exception):
    pass


class NotAPost(Exception):
    pass


# Hararest turns this wording into its "nothing to download in this post" reply.
NOTHING_FOUND = 'No video found in this post'


def walk(value):
    """Yield every JSON object nested in value, in page order."""
    pending = [value]
    while pending:
        item = pending.pop()
        if isinstance(item, dict):
            yield item
            pending.extend(reversed(item.values()))
        elif isinstance(item, list):
            pending.extend(reversed(item))


class FacebookRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if not is_facebook_url(newurl):
            raise OSError('redirect outside Facebook')
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def open_page(url, jar, timeout):
    """Open a Facebook page with the account; return its final address and HTML."""
    cookies = http.cookiejar.MozillaCookieJar(jar)
    cookies.load(ignore_discard=True, ignore_expires=True)
    opener = urllib.request.build_opener(FacebookRedirects, urllib.request.HTTPCookieProcessor(cookies))
    request = urllib.request.Request(url, headers={
        'User-Agent': FACEBOOK_USER_AGENT, 'Accept': 'text/html,application/xhtml+xml', 'Accept-Encoding': 'gzip',
        'Accept-Language': 'en-US,en;q=0.9', 'Sec-Fetch-Mode': 'navigate',
    })
    with opener.open(request, timeout=timeout) as response:
        body = response.read(MAX_PAGE_BYTES)
        if response.headers.get('Content-Encoding') == 'gzip':
            body = zlib.decompressobj(zlib.MAX_WBITS | 16).decompress(body, MAX_PAGE_BYTES)
        return response.geturl(), body.decode('utf-8', 'replace')


def read_scripts(html):
    """Return the JSON a Facebook page embeds."""
    scripts = []
    for script in re.findall(r'<script type="application/json"[^>]*>(.*?)</script>', html, re.DOTALL):
        try:
            scripts.append(json.loads(script))
        except ValueError:
            pass
    return scripts


def is_post_url(url):
    """Posts and photos are read from their page; reels and videos go straight to yt-dlp."""
    return re.search(r'^/(?:story\.php|permalink\.php|photo(?:\.php)?)/?$|/(?:posts|permalink|photos|share)/',
                     urlsplit(url).path) is not None


def linked_photo(url):
    """Return the photo id when the link points at one photo."""
    parts = urlsplit(url)
    if not re.search(r'^/photo(?:\.php)?/?$|/photos/', parts.path):
        return None
    ids = parse_qs(parts.query).get('fbid') or re.findall(r'\d{6,}', parts.path)
    return ids[-1] if ids else None


def linked_videos(url):
    """Return the numbers in a reel or video link; one of them is the video."""
    return set(re.findall(r'\d{6,}', url))


def linked_posts(url, scripts):
    """Return the post numbers a link can stand for."""
    ids = set(re.findall(r'\d{6,}', url))
    if 'pfbid' in url:
        # Such links hide the post number; the page names it as base64("S:_I<user>:<post>:<post>").
        for item in walk(scripts):
            try:
                ids.update(base64.b64decode(item['storyID']).decode().split(':')[2:])
            except (KeyError, TypeError, ValueError):
                pass
    return ids


def read_photos(items):
    """Return {photo id: largest version}, in page order."""
    photos = {}
    for item in walk(items):
        if item.get('__typename') != 'Photo' or not item.get('id'):
            continue
        for field in ('viewer_image', 'photo_image', 'image'):
            image = item.get(field)
            if not isinstance(image, dict):
                continue
            url, width = str(image.get('uri')), image.get('width') or 0
            if re.match(r'https://[\w.-]+\.fbcdn\.net/', url) and width > photos.get(item['id'], {'width': -1})['width']:
                photos[item['id']] = {'url': url, 'width': width, 'height': image.get('height') or 0}
    return photos


def read_videos(items):
    return {item['id'] for item in walk(items) if item.get('__typename') == 'Video' and item.get('id')}


def ask_yt_dlp(url, options, directory, timeout):
    """Run yt-dlp in directory and return what it says about url."""
    try:
        result = subprocess.run(
            [sys.executable, str(YTDLP_PATH), '--ignore-config', '--no-cache-dir', '--no-playlist', '--skip-download',
             *options, '--dump-single-json', '--', url],
            env={'PATH': os.environ.get('PATH', os.defpath), 'HOME': str(directory)},
            cwd=directory, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=timeout)
    except subprocess.TimeoutExpired:
        raise LookupFailed('timeout') from None
    if result.returncode != 0:
        error = re.search(r'^ERROR:.*$', result.stderr.decode('utf-8', 'replace'), re.MULTILINE)
        raise LookupFailed(error[0][:300] if error else 'no error line')
    try:
        return json.loads(result.stdout)
    except ValueError:
        raise LookupFailed('unusable output') from None


def lookup_videos(url, owned, jar, timeout):
    """Run yt-dlp and return the videos whose id is in owned.

    A logged-in page also carries the account's news feed, and yt-dlp happily
    returns a video from there when the link itself has none.
    """
    # yt-dlp does not know /<user>/posts/<title>/<id>, but the title is optional.
    url = re.sub(r'(/posts/)[^/?]+/(\d+)', r'\1\2', url)
    data = ask_yt_dlp(url, ['--use-extractors', 'facebook.*', '--socket-timeout', '10', '--retries', '1', '--cookies', str(jar)],
                      jar.parent, timeout)
    try:
        videos = [video for video in data.get('entries') or [data] if video.get('id') in owned]
        if not videos:
            raise LookupFailed(NOTHING_FOUND)
        # yt-dlp repeats cookies and headers inside each format; never forward those.
        return {'thumbnail': videos[0].get('thumbnail'),
                'formats': [{key: item.get(key) for key in FACEBOOK_FORMAT_FIELDS}
                            for video in videos for item in video['formats']]}
    except (KeyError, TypeError, AttributeError):
        raise LookupFailed('unusable output') from None


def read_post(url, jar, timeout):
    """Open a post or photo; return its final address, photos, photo count and video ids."""
    deadline = time.monotonic() + timeout

    def read(link):
        try:
            address, html = open_page(link, jar, min(max(deadline - time.monotonic(), 0.1), 10))
        except (OSError, HTTPException, EOFError, zlib.error):
            raise LookupFailed('page could not be opened') from None
        return address, html, read_scripts(html)

    # Only the www site embeds the JSON read here.
    address, html, scripts = read(re.sub(r'^https://(?:[\w-]+\.)?facebook\.com/', 'https://www.facebook.com/', url))
    if not is_post_url(address) and '/login' not in address:
        return {'address': address, 'images': [], 'photoCount': 0, 'videos': list(linked_videos(address))}

    photo = linked_photo(address)
    if photo:
        photos = {key: value for key, value in read_photos(scripts).items() if key == photo}
        videos, count = set(), len(photos)
    else:
        ids = linked_posts(address, scripts)
        parts = [story.get(key) for story in walk(scripts) if story.get('post_id') in ids
                 for key in ('attachments', 'attached_story')]
        photos, videos = read_photos(parts), read_videos(parts)
        albums = [item['all_subattachments'] for item in walk(parts) if isinstance(item.get('all_subattachments'), dict)]
        count = max([len(photos)] + [(album.get('count') or 0) - len(videos) for album in albums])
        if photos:
            # The post shows five photos at most, and a single one only in a small size.
            token = next((item['mediaset_token'] for item in walk(parts) if item.get('mediaset_token')), None)
            more = None
            if count == 1:
                more = f'https://www.facebook.com/photo/?fbid={next(iter(photos))}'
            elif count > len(photos) and token:
                more = f'https://www.facebook.com/media/set/?set={token}'
            try:
                extra = read(more)[2] if more else []
            except LookupFailed:
                extra = []
            for key, value in read_photos(extra).items():
                if key in photos or len(photos) < count:
                    photos[key] = max(photos.get(key, value), value, key=lambda image: image['width'])

    if not videos and not photos:
        if '/login' in address or '"USER_ID":"0"' in html.replace(' ', ''):
            raise LookupFailed('Seen without being logged-in: the cookies have expired')
        raise LookupFailed(NOTHING_FOUND)
    return {'address': address, 'images': list(photos.values()), 'photoCount': count, 'videos': list(videos)}


def read_post_apart(url, jar, timeout):
    """Run read_post in a process of its own.

    A parsed page takes 30-70 MB, and Python keeps most of that for itself
    afterwards. A process that ends returns all of it before yt-dlp starts.
    """
    try:
        result = subprocess.run(
            [sys.executable, str(READER_PATH), 'read-post'],
            # One second less, so that a slow second page still leaves the photos of the first.
            input=json.dumps({'url': url, 'jar': str(jar), 'timeout': timeout - 1}).encode(),
            env={'PATH': os.environ.get('PATH', os.defpath), 'HOME_HELPER_TOKEN': TOKEN, 'HOME_HELPER_BIND': BIND},
            cwd=jar.parent, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=timeout)
    except subprocess.TimeoutExpired:
        raise LookupFailed('timeout') from None
    try:
        value = json.loads(result.stdout)
        if 'error' in value:
            raise LookupFailed(value['error'])
        return value['address'], value['images'], value['photoCount'], set(value['videos'])
    except (ValueError, KeyError, TypeError):
        raise LookupFailed('unusable output') from None


def lookup_facebook(url, cookies):
    """Return the videos and photos of one link, seen with the account."""
    deadline = time.monotonic() + FACEBOOK_TIMEOUT
    remaining = lambda: max(deadline - time.monotonic(), 0.1)
    with tempfile.TemporaryDirectory(prefix='hararest-facebook-') as directory:
        # yt-dlp rewrites its jar on exit; a copy keeps a bad reply from logging the account out.
        jar = Path(directory) / 'cookies.txt'
        with os.fdopen(os.open(jar, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'wb') as handle:
            handle.write(cookies)

        images, count, videos = [], 0, linked_videos(url)
        if is_post_url(url):
            url, images, count, videos = read_post_apart(url, jar, remaining())
        found = {'thumbnail': None, 'formats': []}
        if videos or not images:
            try:
                found = lookup_videos(url, videos, jar, remaining())
            except LookupFailed:
                if not images:
                    raise
        return {**found, 'thumbnail': found['thumbnail'] or (images[0]['url'] if images else None),
                'images': images, 'photoCount': count}


def instagram_post(value):
    """Return the address of the post that a link points at, or None."""
    if not is_url_of(INSTAGRAM_HOSTS, value):
        return None
    # A link can name the author before the post.
    path = re.fullmatch(r'(?:/(?!share/)[A-Za-z0-9_.]+)?/(p|reel|reels|tv)/([A-Za-z0-9_-]+)/?', urlsplit(value).path)
    return f'https://www.instagram.com/{path[1]}/{path[2]}/' if path else None


class NoRedirects(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args):
        return None


def share_link(value):
    """Return the address of a link from Instagram's share button, or None. Its code is not that of the post."""
    if not is_url_of(INSTAGRAM_HOSTS, value):
        return None
    path = re.fullmatch(r'/share/((?:(?:p|reel|reels|tv)/)?[A-Za-z0-9_-]+)/?', urlsplit(value).path)
    return f'https://www.instagram.com/share/{path[1]}/' if path else None


def open_share_link(link, timeout):
    """Return the address of the post behind a share link.

    Instagram redirects to it, except for browsers: those get a page with a script.
    """
    try:
        with urllib.request.build_opener(NoRedirects).open(link, timeout=timeout):
            target = ''
    except urllib.error.HTTPError as error:
        with error:
            target = error.headers.get('Location') or ''
            if error.code == 429 or error.code >= 500:
                raise LookupFailed('share link could not be opened') from None
    except (OSError, HTTPException, ValueError):
        raise LookupFailed('share link could not be opened') from None
    if '/accounts/login' in target:
        raise LookupFailed('share link was redirected to the login page')
    post = instagram_post(urljoin(link, target))
    if post is None:
        raise NotAPost()
    return post


def lookup_instagram(post, share=None):
    """Return the versions of every video and photo in a public post. A photo has only a thumbnail.

    With share the post is the one behind that link.
    """
    deadline = time.monotonic() + INSTAGRAM_TIMEOUT
    if share:
        post = open_share_link(share, INSTAGRAM_SHARE_TIMEOUT)
    with tempfile.TemporaryDirectory(prefix='hararest-instagram-') as directory:
        data = ask_yt_dlp(post, ['--use-extractors', 'instagram', '--ignore-no-formats-error', '--socket-timeout', '6'],
                          directory, max(deadline - time.monotonic(), 0.1))
    try:
        return {'entries': [{
            'thumbnail': entry.get('thumbnail'),
            'formats': [{key: item.get(key) for key in INSTAGRAM_FORMAT_FIELDS} for item in entry.get('formats') or []],
        } for entry in data.get('entries') or [data]]}
    except (TypeError, AttributeError):
        raise LookupFailed('unusable output') from None


def open_bilibili(url, headers):
    """Return the status, redirect target and body of any answer Bilibili gives."""
    request = urllib.request.Request(url, headers={name: headers[name] for name in BILIBILI_HEADERS if name in headers})
    try:
        try:
            response = urllib.request.build_opener(NoRedirects).open(request, timeout=BILIBILI_TIMEOUT)
        except urllib.error.HTTPError as error:
            response = error
        with response:
            body = response.read(MAX_BILIBILI_BYTES + 1)
            if len(body) > MAX_BILIBILI_BYTES:
                raise LookupFailed('too large')
            return response.status, response.headers.get('Location'), body
    except (OSError, HTTPException, ValueError):
        raise LookupFailed('page could not be opened') from None


def etag_for(data):
    return f'"{hashlib.sha256(data).hexdigest()}"'


class Handler(BaseHTTPRequestHandler):
    def setup(self):
        super().setup()
        self.connection.settimeout(3)

    def log_message(self, *args):
        pass  # Never log credentials, paths, cookies or lyric content.

    def authorized(self):
        return hmac.compare_digest(self.headers.get('Authorization', ''), 'Bearer ' + TOKEN)

    def send(self, status, body, content_type, etag=None, headers={}):
        self.send_response(status)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(body)))
        self.send_header('Cache-Control', 'no-store')
        if etag is not None:
            self.send_header('ETag', etag)
        for name, value in headers.items():
            self.send_header(name, value)
        self.send_header('Connection', 'close')
        self.end_headers()
        self.wfile.write(body)

    def reply(self, status, value, etag=None):
        self.send(status, json.dumps(value, ensure_ascii=False).encode(), 'application/json; charset=utf-8', etag=etag)

    def do_GET(self):
        if not self.authorized():
            return self.reply(401, {'error': 'unauthorized'})
        if self.path == '/health':
            return self.reply(200, {
                'ok': True, 'cookies': read_cookies() is not None, 'facebook': read_facebook_cookies() is not None,
            })
        if self.path == '/cookies':
            data = read_cookies()
            if data is None:
                return self.reply(404, {'error': 'cookies_unavailable'})
            return self.send(200, data, 'text/plain; charset=utf-8', etag=etag_for(data))
        match = re.fullmatch(r'/lyrics/([A-Za-z0-9_-]{11})', self.path)
        if not match:
            return self.reply(404, {'error': 'not_found'})
        try:
            env = {**os.environ, 'HARAREST_YTMUSIC_COOKIE_PATH': str(COOKIE_PATH)}
            with LYRICS_LOCK:
                result = subprocess.run([sys.executable, str(ROOT / 'ytmusic_lyrics.py'), match[1]], env=env,
                                        stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=15, check=True)
            if len(result.stdout) > 256 * 1024:
                raise ValueError()
            value = json.loads(result.stdout)
        except (subprocess.SubprocessError, ValueError):
            return self.reply(502, {'error': 'lookup_failed'})
        return self.reply(200, value)

    def do_POST(self):
        if not self.authorized():
            return self.reply(401, {'error': 'unauthorized'})
        if self.path not in ('/facebook', '/instagram', '/bilibili'):
            return self.reply(404, {'error': 'not_found'})
        try:
            length = int(self.headers.get('Content-Length', ''))
        except ValueError:
            return self.reply(411, {'error': 'length_required'})
        if length > 4096:
            return self.reply(413, {'error': 'invalid_length'})
        try:
            question = json.loads(self.rfile.read(max(length, 0)))
            url = question['url']
        except (ValueError, KeyError, TypeError):
            return self.reply(400, {'error': 'invalid_request'})
        if self.path == '/bilibili':
            return self.answer_bilibili(url, question.get('headers'))
        if self.path == '/instagram':
            return self.answer_instagram(url)
        if not is_facebook_url(url):
            return self.reply(400, {'error': 'invalid_url'})
        cookies = read_facebook_cookies()
        if cookies is None:
            return self.reply(404, {'error': 'cookies_unavailable'})
        if not FACEBOOK_LOCK.acquire(timeout=FACEBOOK_WAIT):
            return self.reply(429, {'error': 'busy'})
        try:
            value = lookup_facebook(url, cookies)
        except LookupFailed as error:
            return self.reply(422, {'error': 'lookup_failed', 'detail': str(error)})
        finally:
            FACEBOOK_LOCK.release()
        return self.reply(200, value)

    def answer_instagram(self, url):
        post, share = instagram_post(url), share_link(url)
        if post is None and share is None:
            return self.reply(400, {'error': 'invalid_url'})
        if not INSTAGRAM_LOCK.acquire(timeout=INSTAGRAM_WAIT):
            return self.reply(429, {'error': 'busy'})
        try:
            value = lookup_instagram(post, share)
        except NotAPost:
            return self.reply(422, {'error': 'not_a_post'})
        except LookupFailed as error:
            return self.reply(422, {'error': 'lookup_failed', 'detail': str(error)})
        finally:
            INSTAGRAM_LOCK.release()
        return self.reply(200, value)

    def answer_bilibili(self, url, headers):
        if not isinstance(headers, dict) or not all(isinstance(value, str) for value in headers.values()):
            return self.reply(400, {'error': 'invalid_request'})
        if not is_url_of(BILIBILI_HOSTS, url):
            return self.reply(400, {'error': 'invalid_url'})
        if not BILIBILI_SLOTS.acquire(timeout=BILIBILI_WAIT):
            return self.reply(429, {'error': 'busy'})
        try:
            status, location, body = open_bilibili(url, headers)
        except LookupFailed as error:
            return self.reply(502, {'error': 'lookup_failed', 'detail': str(error)})
        finally:
            BILIBILI_SLOTS.release()
        upstream = {'Upstream-Status': str(status), **({'Upstream-Location': location} if location else {})}
        return self.send(200, body, 'application/octet-stream', headers=upstream)

    def do_PUT(self):
        if not self.authorized():
            return self.reply(401, {'error': 'unauthorized'})
        if self.path != '/cookies':
            return self.reply(404, {'error': 'not_found'})
        try:
            length = int(self.headers.get('Content-Length', ''))
        except ValueError:
            return self.reply(411, {'error': 'length_required'})
        if length <= 0 or length > MAX_COOKIE_BYTES:
            return self.reply(413 if length > MAX_COOKIE_BYTES else 400, {'error': 'invalid_length'})
        data = self.rfile.read(length)
        if len(data) != length or not is_netscape_cookies(data) or not has_youtube_login(data):
            return self.reply(400, {'error': 'invalid_cookies'})
        if_match = self.headers.get('If-Match', '').strip()
        with COOKIES_LOCK:
            current = read_cookies()
            if current is None or not if_match or not hmac.compare_digest(if_match, etag_for(current)):
                return self.reply(412, {'error': 'precondition_failed'})
            try:
                write_cookies_atomic(data)
            except OSError:
                return self.reply(500, {'error': 'write_failed'})
        return self.reply(200, {'ok': True}, etag=etag_for(data))


class Server(ThreadingHTTPServer):
    request_queue_size = 4


def main(args):
    if args != ['read-post']:
        return Server((BIND, 20129), Handler).serve_forever()
    request = json.load(sys.stdin)
    try:
        value = read_post(request['url'], request['jar'], request['timeout'])
    except LookupFailed as error:
        value = {'error': str(error)}
    json.dump(value, sys.stdout)


if __name__ == '__main__':
    main(sys.argv[1:])
