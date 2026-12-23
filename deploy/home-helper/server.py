"""Private Hararest home helper: lyrics, YouTube cookies and Facebook lookups.

Endpoints (all require ``Authorization: Bearer <HOME_HELPER_TOKEN>``):
  GET /health            -> {"ok": true, "cookies": bool}
  GET /lyrics/<videoId>  -> timed YouTube Music lyrics (JSON)
  GET /cookies           -> Netscape cookie file for yt-dlp (text/plain)
  PUT /cookies           -> save yt-dlp rotated cookies (requires matching If-Match ETag)
  POST /facebook         -> video links for {"url": ...}, looked up with the Facebook
                            account whose cookies stay here (no endpoint returns them)

Bind exclusively to the tailnet address. Never log credentials or content.
"""
import base64
import hashlib
import hmac
import json
import os
import re
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parent
TOKEN = os.environ['HOME_HELPER_TOKEN']
BIND = os.environ['HOME_HELPER_BIND']
COOKIE_PATH = Path(os.environ.get('HOME_HELPER_COOKIE_PATH') or ROOT / 'cookies.txt')
FACEBOOK_COOKIE_PATH = ROOT / 'facebook-cookies.txt'
YTDLP_PATH = ROOT / 'yt-dlp'
MAX_COOKIE_BYTES = 48 * 1024
FACEBOOK_HOSTS = ('facebook.com', 'fb.watch', 'fb.gg')
FACEBOOK_FORMAT_FIELDS = ('format_id', 'ext', 'url', 'height', 'vcodec', 'acodec', 'filesize')
# Heroku drops a request after 30 s; both limits together must stay below
# HOME_LOOKUP_TIMEOUT_MS in src/modules/facebook/facebook.service.ts.
FACEBOOK_WAIT = 4
FACEBOOK_TIMEOUT = 16
# Requests run in parallel threads, but each kind of work stays one at a time.
LYRICS_LOCK = threading.Lock()
COOKIES_LOCK = threading.Lock()
FACEBOOK_LOCK = threading.Lock()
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


def is_facebook_url(value):
    if not isinstance(value, str) or len(value) > 2048:
        return False
    try:
        url = urlsplit(value)
        host, port = url.hostname or '', url.port
    except ValueError:
        return False
    return (url.scheme == 'https' and port is None and '@' not in url.netloc
            and any(host == name or host.endswith('.' + name) for name in FACEBOOK_HOSTS))


class LookupFailed(Exception):
    pass


def walk(value):
    """Yield every JSON object nested in value."""
    pending = [value]
    while pending:
        item = pending.pop()
        if isinstance(item, dict):
            yield item
            pending.extend(item.values())
        elif isinstance(item, list):
            pending.extend(item)


def owned_videos(url, html):
    """Return the ids of the videos that belong to the linked reel, video or post.

    A logged-in page also carries the account's news feed and comments, and
    yt-dlp happily returns a video from there when the post itself has none.
    """
    scripts = []
    for script in re.findall(r'<script type="application/json"[^>]*>(.*?)</script>', html, re.DOTALL):
        try:
            scripts.append(json.loads(script))
        except ValueError:
            pass
    ids = set(re.findall(r'\d{6,}', url))
    if 'pfbid' in url:
        # Such links hide the post number; the page names it as base64("S:_I<user>:<post>:<post>").
        for item in walk(scripts):
            try:
                ids.update(base64.b64decode(item['storyID']).decode().split(':')[2:])
            except (KeyError, TypeError, ValueError):
                pass
    videos = set(ids)
    for story in walk(scripts):
        if story.get('post_id') in ids:
            videos.update(item['id'] for item in walk([story.get('attachments'), story.get('attached_story')])
                          if item.get('__typename') == 'Video' and item.get('id'))
    return videos


def lookup_facebook(url, cookies):
    """Run yt-dlp with the account and keep only the fields Hararest needs."""
    with tempfile.TemporaryDirectory(prefix='hararest-facebook-') as directory:
        # yt-dlp rewrites its jar on exit; a copy keeps a bad reply from logging the account out.
        jar = Path(directory) / 'cookies.txt'
        with os.fdopen(os.open(jar, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), 'wb') as handle:
            handle.write(cookies)
        try:
            result = subprocess.run(
                [sys.executable, str(YTDLP_PATH), '--ignore-config', '--no-cache-dir', '--use-extractors', 'facebook.*',
                 '--no-playlist', '--skip-download', '--write-pages', '--socket-timeout', '10', '--retries', '1',
                 '--cookies', str(jar), '--dump-single-json', '--', url],
                env={'PATH': os.environ.get('PATH', os.defpath), 'HOME': directory},
                cwd=directory, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                timeout=FACEBOOK_TIMEOUT)
        except subprocess.TimeoutExpired:
            raise LookupFailed('timeout') from None
        html = ''.join(dump.read_text('utf-8', 'replace') for dump in Path(directory).glob('*.dump'))
    if result.returncode != 0:
        error = re.search(r'^ERROR:.*$', result.stderr.decode('utf-8', 'replace'), re.MULTILINE)
        raise LookupFailed(error[0][:300] if error else 'no error line')
    try:
        data = json.loads(result.stdout)
        owned = owned_videos(url, html)
        videos = [video for video in data.get('entries') or [data] if video.get('id') in owned]
        if not videos:
            # Hararest turns this wording into its "no video in this post" reply.
            raise LookupFailed('No video found in this post')
        # yt-dlp repeats cookies and headers inside each format; never forward those.
        return {'thumbnail': videos[0].get('thumbnail'),
                'formats': [{key: item.get(key) for key in FACEBOOK_FORMAT_FIELDS}
                            for video in videos for item in video['formats']]}
    except (ValueError, KeyError, TypeError, AttributeError):
        raise LookupFailed('unusable output') from None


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

    def send(self, status, body, content_type, etag=None):
        self.send_response(status)
        self.send_header('Content-Type', content_type)
        self.send_header('Content-Length', str(len(body)))
        self.send_header('Cache-Control', 'no-store')
        if etag is not None:
            self.send_header('ETag', etag)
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
        if self.path != '/facebook':
            return self.reply(404, {'error': 'not_found'})
        try:
            length = int(self.headers.get('Content-Length', ''))
        except ValueError:
            return self.reply(411, {'error': 'length_required'})
        if length > 4096:
            return self.reply(413, {'error': 'invalid_length'})
        try:
            url = json.loads(self.rfile.read(max(length, 0)))['url']
        except (ValueError, KeyError, TypeError):
            return self.reply(400, {'error': 'invalid_request'})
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


if __name__ == '__main__':
    Server((BIND, 20129), Handler).serve_forever()
