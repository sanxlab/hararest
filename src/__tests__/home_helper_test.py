"""Offline tests for the Facebook, Instagram and Bilibili lookups on the private home helper."""

import base64
import http.client
import http.server
import importlib.util
import json
import os
from pathlib import Path
import stat
import sys
import tempfile
import threading
import time
import unittest
from unittest.mock import patch


sys.dont_write_bytecode = True
ROOT = Path(__file__).resolve().parents[2]
TOKEN = "t" * 43
SPEC = importlib.util.spec_from_file_location("home_helper", ROOT / "deploy/home-helper/server.py")
helper = importlib.util.module_from_spec(SPEC)
with patch.dict(os.environ, {"HOME_HELPER_TOKEN": TOKEN, "HOME_HELPER_BIND": "127.0.0.1"}):
    SPEC.loader.exec_module(helper)

REEL = "https://www.facebook.com/reel/959282120454830/?mibextid=rS40"
JAR = (
    "# Netscape HTTP Cookie File\n"
    ".facebook.com\tTRUE\t/\tTRUE\t2147483647\tc_user\t100000000000001\n"
    ".facebook.com\tTRUE\t/\tTRUE\t2147483647\txs\tfixture-secret\n"
)
YOUTUBE_JAR = (
    "# Netscape HTTP Cookie File\n"
    ".youtube.com\tTRUE\t/\tTRUE\t2147483647\t__Secure-3PAPISID\tfixture-secret\n"
)
POST = "https://www.facebook.com/story.php?story_fbid=3233190670208056&id=100005514648322"
DUMP = {
    "id": "959282120454830",
    "title": "private title",
    "thumbnail": "https://scontent.xx.fbcdn.net/t.jpg",
    "formats": [{
        "format_id": "hd", "ext": "mp4", "url": "https://video.xx.fbcdn.net/hd.mp4", "height": 1280,
        "vcodec": "h264", "acodec": "aac", "filesize": 10,
        "cookies": "xs=fixture-secret", "http_headers": {"Cookie": "xs=fixture-secret"},
    }],
}


def video(video_id):
    return {"media": {"__typename": "Video", "id": video_id}}


def photo(photo_id, **sizes):
    """sizes maps a Facebook field to a width; the link tells which one was chosen."""
    return {"media": {"__typename": "Photo", "id": photo_id, **{
        field: {"uri": f"https://scontent.xx.fbcdn.net/{photo_id}-{width}.jpg", "width": width, "height": width * 2}
        for field, width in sizes.items()
    }}}


def page(*stories, story_id="", user="100000000000001"):
    """A logged-in Facebook page: every story sits in its own JSON script."""
    scripts = [{"require": [{"result": {"data": {"node": story}}}]} for story in stories]
    scripts.append({"route": {"props": {"storyID": story_id}}, "USER_ID": user})
    return "<html>" + "".join(
        f'<script type="application/json" data-sjs>{json.dumps(script)}</script>' for script in scripts
    ) + '<script type="application/json">broken</script></html>'


FEED = {"post_id": "1178281638463102", "attachments": [video("1519268287058055")]}


# Runs the real page reader in its own process; only the network is replaced.
READER = '''
import importlib.util, json, os, sys, time
from pathlib import Path
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location("home_helper", {server!r})
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)
root = Path({root!r})

def open_page(url, jar, timeout):
    with open(root / "opened.jsonl", "a") as log:
        log.write(json.dumps({{"url": url, "pid": os.getpid()}}) + "\\n")
    assert "fixture-secret" in Path(jar).read_text() and timeout > 0
    for part, (final, html) in json.loads((root / "pages.json").read_text()).items():
        if part in url:
            if html is None:
                time.sleep(30)
            return final or url, html
    raise OSError("unreachable")

helper.open_page = open_page
helper.main(sys.argv[1:])
'''


class FacebookLookupTest(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.jar = self.root / "facebook-cookies.txt"
        self.jar.write_text(JAR)
        self.seen = self.root / "seen.json"
        for name, value in {
            "FACEBOOK_COOKIE_PATH": self.jar,
            "COOKIE_PATH": self.root / "cookies.txt",
            "YTDLP_PATH": self.root / "yt-dlp",
            "READER_PATH": self.root / "reader.py",
        }.items():
            patcher = patch.object(helper, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        (self.root / "reader.py").write_text(READER.format(server=str(ROOT / "deploy/home-helper/server.py"), root=str(self.root)))
        self.pages = {}
        self.yt_dlp(stdout=json.dumps(DUMP))
        self.server = helper.Server(("127.0.0.1", 0), helper.Handler)
        thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

    @property
    def pages(self):
        return json.loads((self.root / "pages.json").read_text())

    @pages.setter
    def pages(self, value):
        """Prepare {part of a link: (address it ends at, html)}; html None never answers."""
        (self.root / "pages.json").write_text(json.dumps(value))

    @property
    def opened(self):
        """Every page opened so far, with the process that opened it."""
        log = self.root / "opened.jsonl"
        return [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []

    def yt_dlp(self, stdout="", stderr="", code=0, sleep=0, page=""):
        """Install a stand-in yt-dlp that records how it was called."""
        (self.root / "yt-dlp").write_text(
            "import json, os, sys, time\n"
            "jar = sys.argv[sys.argv.index('--cookies') + 1]\n"
            "record = {'argv': sys.argv[1:], 'jar': jar, 'contents': open(jar).read(),\n"
            "          'mode': os.stat(jar).st_mode & 0o777, 'env': dict(os.environ)}\n"
            f"json.dump(record, open({str(self.seen)!r}, 'w'))\n"
            "open(jar, 'w').write('logged out')\n"
            "if '--write-pages' in sys.argv:\n"
            f"    open('1_https_-_www.facebook.com.dump', 'w').write({page!r})\n"
            f"time.sleep({sleep})\n"
            f"sys.stdout.write({stdout!r})\n"
            f"sys.stderr.write({stderr!r})\n"
            f"sys.exit({code})\n"
        )

    def request(self, method="POST", path="/facebook", body=None, token=TOKEN):
        connection = http.client.HTTPConnection(*self.server.server_address, timeout=20)
        self.addCleanup(connection.close)
        payload = json.dumps({"url": REEL}) if body is None else body
        connection.request(method, path, body=payload if method == "POST" else None,
                           headers={"Authorization": f"Bearer {token}"})
        response = connection.getresponse()
        return response.status, response.read().decode()

    def test_returns_only_the_fields_hararest_needs(self):
        status, body = self.request()
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(body), {
            "thumbnail": "https://scontent.xx.fbcdn.net/t.jpg",
            "formats": [{
                "format_id": "hd", "ext": "mp4", "url": "https://video.xx.fbcdn.net/hd.mp4",
                "height": 1280, "vcodec": "h264", "acodec": "aac", "filesize": 10,
            }],
            "images": [], "photoCount": 0,
        })
        self.assertNotIn("fixture-secret", body)

    def test_runs_yt_dlp_with_a_private_temporary_jar(self):
        self.request()
        seen = json.loads(self.seen.read_text())
        self.assertEqual(seen["contents"], JAR)
        self.assertEqual(seen["mode"], stat.S_IRUSR | stat.S_IWUSR)
        self.assertNotEqual(seen["jar"], str(self.jar))
        self.assertFalse(Path(seen["jar"]).parent.exists())
        self.assertEqual(self.jar.read_text(), JAR)
        self.assertEqual(seen["argv"][-2:], ["--", REEL])
        self.assertIn("--ignore-config", seen["argv"])
        # Without this, a link could make the Pi fetch something else.
        self.assertEqual(seen["argv"][seen["argv"].index("--use-extractors") + 1], "facebook.*")
        self.assertNotIn(TOKEN, seen["env"].values())

    def lookup(self, url, page_html, *video_ids):
        """Look url up while yt-dlp reports these videos; return the format ids that come back."""
        videos = [{"id": item, "thumbnail": f"https://x/{item}", "formats": [{"format_id": item}]} for item in video_ids]
        self.yt_dlp(stdout=json.dumps(videos[0] if len(videos) == 1 else {"entries": videos}), page=page_html)
        self.pages = {"facebook.com": (None, page_html)}
        status, body = self.request(body=json.dumps({"url": url}))
        value = json.loads(body)
        return [item["format_id"] for item in value["formats"]] if status == 200 else (status, value)

    # The page of a logged-in account also carries its news feed, and yt-dlp
    # returns a video from there when the post itself has none.
    NONE = (422, {"error": "lookup_failed", "detail": "No video found in this post"})

    def test_never_returns_a_video_from_the_news_feed(self):
        story = {"post_id": "3233190670208056", "attached_story": {"attachments": [{"media": {"__typename": "Photo", "id": "1"}}]}}
        self.assertEqual(self.lookup(POST, page(story, FEED), "1519268287058055"), self.NONE)
        self.assertEqual(self.lookup(POST, page(FEED), "1519268287058055"), self.NONE)

    def test_never_returns_a_video_from_the_comments(self):
        story = {"post_id": "3233190670208056", "attachments": [],
                 "feedback": {"comments": [{"attachments": [video("77")]}]}}
        self.assertEqual(self.lookup(POST, page(story), "77"), self.NONE)

    def test_never_returns_another_reel(self):
        self.assertEqual(self.lookup(REEL, page(FEED), "1519268287058055"), self.NONE)

    def test_returns_the_video_of_a_post_and_of_the_post_it_shares(self):
        own = {"post_id": "3233190670208056", "attachments": [video("55")]}
        shared = {"post_id": "3233190670208056", "attached_story": {"post_id": "9", "attachments": [video("55")]}}
        for story in [own, shared]:
            with self.subTest(story=story):
                self.assertEqual(self.lookup(POST, page(FEED, story), "55"), ["55"])

    def test_keeps_only_the_videos_of_the_post(self):
        story = {"post_id": "3233190670208056", "attachments": [{"nodes": [video("55"), video("56")]}]}
        self.assertEqual(self.lookup(POST, page(story, FEED), "55", "1519268287058055", "56"), ["55", "56"])

    def test_resolves_a_pfbid_link_to_its_post(self):
        story_id = base64.b64encode(b"S:_I100005514648322:3233190670208056:3233190670208056").decode()
        url = "https://www.facebook.com/someone/posts/pfbid02BkPXTGsUbD5sLL"
        own = {"post_id": "3233190670208056", "attachments": [video("55")]}
        self.assertEqual(self.lookup(url, page(own, FEED, story_id=story_id), "55"), ["55"])
        self.assertEqual(self.lookup(url, page(own, FEED, story_id=story_id), "1519268287058055"), self.NONE)
        self.assertEqual(self.lookup(url, page(own, FEED, story_id="broken"), "55"), self.NONE)

    def photos(self, url=POST):
        """Return the photo names and the photo count for url."""
        status, body = self.request(body=json.dumps({"url": url}))
        value = json.loads(body)
        if status != 200:
            return status, value
        return [item["url"].rsplit("/", 1)[1] for item in value["images"]], value["photoCount"]

    def test_returns_a_shared_photo_in_full_size_without_starting_yt_dlp(self):
        shared = {"post_id": "3233190670208056", "attached_story": {"post_id": "9", "attachments": [photo("71", photo_image=516)]}}
        self.pages = {"story.php": (None, page(shared, FEED)), "/photo/?fbid=71": (None, page(photo("71", image=1198)))}
        status, body = self.request(body=json.dumps({"url": POST}))
        self.assertEqual((status, json.loads(body)), (200, {
            "thumbnail": "https://scontent.xx.fbcdn.net/71-1198.jpg", "formats": [], "photoCount": 1,
            "images": [{"url": "https://scontent.xx.fbcdn.net/71-1198.jpg", "width": 1198, "height": 2396}],
        }))
        self.assertFalse(self.seen.exists())

    def test_keeps_the_small_photo_when_the_photo_page_fails(self):
        self.pages = {"story.php": (None, page({"post_id": "3233190670208056", "attachments": [photo("71", photo_image=516)]}))}
        self.assertEqual(self.photos(), (["71-516.jpg"], 1))

    def test_returns_an_album_in_order(self):
        album = {"post_id": "3233190670208056", "attachments": [{"all_subattachments": {"count": 3, "nodes": [
            photo("73", image=472, viewer_image=1080), photo("71", image=472, viewer_image=1080), photo("72", viewer_image=1080),
        ]}}]}
        self.pages = {"story.php": (None, page(album, FEED))}
        self.assertEqual(self.photos(), (["73-1080.jpg", "71-1080.jpg", "72-1080.jpg"], 3))
        self.assertEqual(len(self.opened), 1)

    def test_completes_a_long_album_from_its_set_page(self):
        album = {"post_id": "3233190670208056", "attachments": [{"mediaset_token": "pcb.99", "all_subattachments": {
            "count": 4, "nodes": [photo("71", viewer_image=1080), photo("72", viewer_image=1080)]}}]}
        rest = [photo(item, image=960) for item in ("71", "72", "73", "74")]
        self.pages = {"story.php": (None, page(album)), "/media/set/?set=pcb.99": (None, page(*rest))}
        self.assertEqual(self.photos(), (["71-1080.jpg", "72-1080.jpg", "73-960.jpg", "74-960.jpg"], 4))

    def test_reports_the_real_count_when_the_set_page_fails(self):
        album = {"post_id": "3233190670208056", "attachments": [{"mediaset_token": "pcb.99", "all_subattachments": {
            "count": 4, "nodes": [photo("71", viewer_image=1080), photo("72", viewer_image=1080)]}}]}
        self.pages = {"story.php": (None, page(album))}
        self.assertEqual(self.photos(), (["71-1080.jpg", "72-1080.jpg"], 4))

    def test_returns_only_the_linked_photo(self):
        html = page(photo("1711533607008675", image=1080), photo("1711533607008676", image=1080), FEED)
        self.pages = {"facebook.com": (None, html)}
        for url in ["https://www.facebook.com/photo/?fbid=1711533607008675&set=pcb.1711555837006452",
                    "https://www.facebook.com/photo.php?fbid=1711533607008675",
                    "https://www.facebook.com/NASA/photos/a.123456789/1711533607008675/"]:
            with self.subTest(url=url):
                self.assertEqual(self.photos(url), (["1711533607008675-1080.jpg"], 1))

    def test_returns_the_photos_and_videos_of_a_mixed_post(self):
        mixed = {"post_id": "3233190670208056", "attachments": [video("55"), photo("71", viewer_image=1080), photo("72", viewer_image=1080)]}
        self.assertEqual(self.lookup(POST, page(mixed, FEED), "55", "1519268287058055"), ["55"])
        self.assertEqual(self.photos(), (["71-1080.jpg", "72-1080.jpg"], 2))

    def test_keeps_the_photos_when_the_video_lookup_fails(self):
        mixed = {"post_id": "3233190670208056", "attachments": [video("55"), photo("71", viewer_image=1080), photo("72", viewer_image=1080)]}
        self.pages = {"story.php": (None, page(mixed))}
        self.yt_dlp(stderr="ERROR: [facebook] 1: broken\n", code=1)
        self.assertEqual(self.photos(), (["71-1080.jpg", "72-1080.jpg"], 2))

    def test_ignores_photos_from_elsewhere_and_links_outside_the_cdn(self):
        other = {"post_id": "8", "attachments": [photo("80", viewer_image=1080)]}
        comment = {"post_id": "3233190670208056", "attachments": [], "feedback": {"comments": [photo("81", image=960)]}}
        evil = photo("82", viewer_image=1080)
        evil["media"]["viewer_image"]["uri"] = "https://192.168.0.5/x.jpg"
        self.pages = {"story.php": (None, page(other, comment, {"post_id": "3233190670208056", "attachments": [evil]}))}
        self.assertEqual(self.photos(), self.NONE)

    def test_reads_pages_in_a_process_that_is_gone_before_yt_dlp_starts(self):
        """Python keeps the 30-70 MB a page takes; only a process that ends gives them back."""
        mixed = {"post_id": "3233190670208056", "attachments": [video("55"), photo("71", photo_image=516)]}
        self.yt_dlp(stdout=json.dumps({**DUMP, "id": "55"}))
        self.pages = {"story.php": (None, page(mixed)), "/photo/?fbid=71": (None, page(photo("71", image=1198)))}
        running, lookup_videos = [], helper.lookup_videos

        def tracked_lookup(*args):
            for pid in {item["pid"] for item in self.opened}:
                try:
                    os.kill(pid, 0)
                    running.append(pid)
                except ProcessLookupError:
                    pass
            return lookup_videos(*args)

        with patch.object(helper, "lookup_videos", tracked_lookup):
            self.assertEqual(self.photos(), (["71-1198.jpg"], 1))
        self.assertTrue(self.seen.exists())
        self.assertEqual((len(self.opened), len({item["pid"] for item in self.opened}), running), (2, 1, []))

    def test_stops_a_page_that_hangs(self):
        self.pages = {"story.php": (None, None)}
        with patch.object(helper, "FACEBOOK_TIMEOUT", 1):
            started = time.monotonic()
            status, body = self.request(body=json.dumps({"url": POST}))
        self.assertEqual((status, json.loads(body)["detail"]), (422, "timeout"))
        self.assertLess(time.monotonic() - started, 5)
        with self.assertRaises(ProcessLookupError):
            os.kill(self.opened[0]["pid"], 0)

    def test_survives_a_page_reader_that_breaks(self):
        for script in ["raise SystemExit(1)", "print('private feed text')", "print('[]')"]:
            with self.subTest(script=script):
                (self.root / "reader.py").write_text(script)
                status, body = self.request(body=json.dumps({"url": POST}))
                self.assertEqual((status, json.loads(body)["detail"]), (422, "unusable output"))

    def test_follows_a_post_that_opens_as_a_reel(self):
        self.pages = {"story.php": ("https://www.facebook.com/reel/959282120454830/", page(FEED))}
        self.assertEqual(self.request(body=json.dumps({"url": POST}))[0], 200)
        self.assertEqual(json.loads(self.seen.read_text())["argv"][-1], "https://www.facebook.com/reel/959282120454830/")

    def test_does_not_claim_a_post_is_empty_when_the_login_has_expired(self):
        for final, html in [(None, page(FEED, user="0")), ("https://www.facebook.com/login/?next=x", "")]:
            with self.subTest(final=final):
                self.pages = {"story.php": (final, html)}
                status, body = self.request(body=json.dumps({"url": POST}))
                self.assertEqual((status, json.loads(body)["detail"]), (422, "Seen without being logged-in: the cookies have expired"))

    def test_reports_an_unreachable_facebook(self):
        self.pages = {}
        status, body = self.request(body=json.dumps({"url": POST}))
        self.assertEqual((status, json.loads(body)["detail"]), (422, "page could not be opened"))

    def test_requires_the_token(self):
        self.assertEqual(self.request(token="x" * 43)[0], 401)
        self.assertFalse(self.seen.exists())

    def test_rejects_anything_but_a_facebook_link(self):
        for url in [
            "http://www.facebook.com/reel/1/", "https://192.168.0.5/", "https://facebook.com.evil.example/reel/1",
            "https://evilfacebook.com/reel/1", "https://user:pass@www.facebook.com/reel/1/",
            "https://www.facebook.com:8443/reel/1/", "file:///etc/passwd", "https://www.facebook.com/" + "a" * 3000,
            "https://[bad", "", None, 5,
        ]:
            with self.subTest(url=url):
                self.assertEqual(self.request(body=json.dumps({"url": url}))[0], 400)
        for body in ["", "not json", "[]", "null", "{}"]:
            with self.subTest(body=body):
                self.assertEqual(self.request(body=body)[0], 400)
        self.assertEqual(self.request(body="x" * 5000)[0], 413)
        self.assertFalse(self.seen.exists())

    def test_accepts_every_facebook_host_hararest_accepts(self):
        for url in ["https://facebook.com/watch?v=959282120454830", "https://m.facebook.com/reel/959282120454830/",
                    "https://www.facebook.com/someone/videos/a-title/959282120454830/"]:
            with self.subTest(url=url):
                self.assertEqual(self.request(body=json.dumps({"url": url}))[0], 200)
        for url in ["https://fb.watch/abc/", "https://fb.gg/v/1/"]:
            with self.subTest(url=url):
                self.assertNotEqual(self.request(body=json.dumps({"url": url}))[0], 400)

    def test_reports_missing_cookies_without_starting_yt_dlp(self):
        for contents in [None, "broken", YOUTUBE_JAR]:
            with self.subTest(contents=contents):
                self.jar.unlink(missing_ok=True)
                if contents is not None:
                    self.jar.write_text(contents)
                status, body = self.request()
                self.assertEqual((status, json.loads(body)), (404, {"error": "cookies_unavailable"}))
        self.assertFalse(self.seen.exists())

    def test_explains_a_refused_video(self):
        self.yt_dlp(stderr="WARNING: noise\nERROR: [facebook] 1: This video is age-restricted\n", code=1)
        status, body = self.request()
        self.assertEqual((status, json.loads(body)), (422, {
            "error": "lookup_failed", "detail": "ERROR: [facebook] 1: This video is age-restricted",
        }))

    def test_survives_unusable_output_and_a_missing_yt_dlp(self):
        for stdout in ["", "not json", "[]", '{"formats": 5}']:
            with self.subTest(stdout=stdout):
                self.yt_dlp(stdout=stdout)
                self.assertEqual(self.request()[0], 422)
        (self.root / "yt-dlp").unlink()
        self.assertEqual(self.request()[0], 422)

    def test_stops_a_lookup_that_hangs(self):
        self.yt_dlp(stdout=json.dumps(DUMP), sleep=10)
        with patch.object(helper, "FACEBOOK_TIMEOUT", 0.5):
            started = time.monotonic()
            status, body = self.request()
        self.assertEqual((status, json.loads(body)), (422, {"error": "lookup_failed", "detail": "timeout"}))
        self.assertLess(time.monotonic() - started, 5)

    def test_runs_one_lookup_at_a_time_without_blocking_other_requests(self):
        self.yt_dlp(stdout=json.dumps(DUMP), sleep=2)
        first = []
        thread = threading.Thread(target=lambda: first.append(self.request()[0]))
        thread.start()
        while not self.seen.exists():
            time.sleep(0.01)
        started = time.monotonic()
        self.assertEqual(self.request("GET", "/health")[0], 200)
        self.assertLess(time.monotonic() - started, 1)
        with patch.object(helper, "FACEBOOK_WAIT", 0.1):
            status, body = self.request()
        self.assertEqual((status, json.loads(body)), (429, {"error": "busy"}))
        thread.join()
        self.assertEqual(first, [200])
        self.assertEqual(self.request()[0], 200)

    def test_health_reports_facebook_without_exposing_the_jar(self):
        status, body = self.request("GET", "/health")
        self.assertEqual((status, json.loads(body)), (200, {"ok": True, "cookies": False, "facebook": True}))
        for path in ["/facebook", "/facebook-cookies.txt", "/facebook/cookies"]:
            self.assertEqual(self.request("GET", path)[0], 404)


class FakeSite(http.server.BaseHTTPRequestHandler):
    """Answers with what the test put into server.answer and keeps the requests."""

    def do_GET(self):
        self.server.requests.append((self.path, dict(self.headers)))
        status, headers, body, sleep = self.server.answer
        time.sleep(sleep)
        try:
            self.send_response(status)
            for name, value in headers.items():
                self.send_header(name, value)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)
        except ConnectionError:
            pass  # The helper gave up waiting.

    def log_message(self, *args):
        pass


def serve(test, server):
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    test.addCleanup(thread.join)
    test.addCleanup(server.server_close)
    test.addCleanup(server.shutdown)
    return server


def fake_site(test):
    """Every HTTPS connection of the helper ends at the returned stand-in; the rest of urllib is real."""
    site = serve(test, http.server.ThreadingHTTPServer(("127.0.0.1", 0), FakeSite))
    site.requests = []
    patcher = patch.object(
        helper.urllib.request.HTTPSHandler, "https_open",
        lambda handler, request: handler.do_open(
            lambda host, timeout, **_: http.client.HTTPConnection(*site.server_address, timeout=timeout), request))
    patcher.start()
    test.addCleanup(patcher.stop)
    return site


class InstagramTest(unittest.TestCase):
    REEL = "https://www.instagram.com/reel/DgCTwqAClhW/"
    PHOTO = {"id": "a", "title": "private title", "thumbnail": "https://scontent-cgk2-1.cdninstagram.com/a.jpg",
             "thumbnails": [{"url": "https://scontent-cgk2-1.cdninstagram.com/small.jpg"}]}
    VIDEO = {"id": "b", "thumbnail": "https://scontent-cgk2-1.cdninstagram.com/b.jpg", "formats": [
        {"format_id": "1", "ext": "mp4", "url": "https://scontent-cgk2-1.cdninstagram.com/b.mp4", "protocol": "https",
         "vcodec": None, "acodec": None, "http_headers": {"Referer": "https://www.instagram.com/"}},
        {"format_id": "dash-1v", "ext": "mp4", "url": "https://scontent-cgk2-1.cdninstagram.com/v.mp4", "protocol": "https",
         "container": "mp4_dash", "width": 720, "height": 1280, "vcodec": "avc1.4d401f", "acodec": "none", "filesize": 7},
    ]}
    FOUND = {"entries": [
        {"thumbnail": "https://scontent-cgk2-1.cdninstagram.com/a.jpg", "formats": []},
        {"thumbnail": "https://scontent-cgk2-1.cdninstagram.com/b.jpg", "formats": [
            {"url": "https://scontent-cgk2-1.cdninstagram.com/b.mp4", "ext": "mp4", "protocol": "https", "container": None,
             "width": None, "height": None, "vcodec": None, "acodec": None, "filesize": None},
            {"url": "https://scontent-cgk2-1.cdninstagram.com/v.mp4", "ext": "mp4", "protocol": "https", "container": "mp4_dash",
             "width": 720, "height": 1280, "vcodec": "avc1.4d401f", "acodec": "none", "filesize": 7},
        ]},
    ]}

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name)
        self.seen = self.root / "seen.json"
        patcher = patch.object(helper, "YTDLP_PATH", self.root / "yt-dlp")
        patcher.start()
        self.addCleanup(patcher.stop)
        self.yt_dlp(stdout=json.dumps({"_type": "playlist", "title": "private title", "entries": [self.PHOTO, self.VIDEO]}))
        self.site = fake_site(self)
        self.site.answer = 500, {}, b"", 0
        self.server = serve(self, helper.Server(("127.0.0.1", 0), helper.Handler))

    def yt_dlp(self, stdout="", stderr="", code=0, sleep=0):
        """Install a stand-in yt-dlp that records how it was called."""
        (self.root / "yt-dlp").write_text(
            "import json, os, sys, time\n"
            f"json.dump({{'argv': sys.argv[1:], 'env': dict(os.environ), 'cwd': os.getcwd()}}, open({str(self.seen)!r}, 'w'))\n"
            f"time.sleep({sleep})\n"
            f"sys.stdout.write({stdout!r})\n"
            f"sys.stderr.write({stderr!r})\n"
            f"sys.exit({code})\n"
        )

    def ask(self, url=REEL, token=TOKEN, body=None):
        connection = http.client.HTTPConnection(*self.server.server_address, timeout=20)
        self.addCleanup(connection.close)
        connection.request("POST", "/instagram", body=json.dumps({"url": url}) if body is None else body,
                           headers={"Authorization": f"Bearer {token}"})
        response = connection.getresponse()
        return response.status, json.loads(response.read())

    def test_returns_only_the_fields_hararest_needs(self):
        self.assertEqual(self.ask(), (200, self.FOUND))
        self.yt_dlp(stdout=json.dumps(self.VIDEO))  # A post with a single video is not a list.
        self.assertEqual(self.ask(), (200, {"entries": self.FOUND["entries"][1:]}))

    def test_looks_as_a_visitor_and_opens_nothing_but_the_post(self):
        for link in [self.REEL, "https://instagram.com/reel/DgCTwqAClhW?igsh=tracking#x"]:
            with self.subTest(link=link):
                self.assertEqual(self.ask(link)[0], 200)
                seen = json.loads(self.seen.read_text())
                self.assertEqual(seen["argv"][-2:], ["--", self.REEL])
                self.assertEqual(seen["argv"][seen["argv"].index("--use-extractors") + 1], "instagram")
                self.assertIn("--ignore-config", seen["argv"])
                # yt-dlp calls a photo a post without video formats.
                self.assertIn("--ignore-no-formats-error", seen["argv"])
                self.assertFalse([item for item in seen["argv"] if "cookies" in item])
                self.assertEqual(seen["env"]["HOME"], seen["cwd"])
                self.assertFalse(Path(seen["cwd"]).exists())
                self.assertNotIn(TOKEN, seen["env"].values())

    def test_rejects_anything_but_an_instagram_post(self):
        self.assertEqual(self.ask(token="x" * 43)[0], 401)
        for url in [
            "http://www.instagram.com/reel/1/", "https://192.168.0.5/p/1/", "https://instagram.com.evil.example/p/1/",
            "https://evilinstagram.com/p/1/", "https://user:pass@www.instagram.com/p/1/", "https://www.instagram.com:8443/p/1/",
            "https://www.facebook.com/reel/1/", "https://www.instagram.com/", "https://www.instagram.com/natgeo/",
            "https://www.instagram.com/stories/natgeo/1/", "https://www.instagram.com/p/a%2Fb/", "https://www.instagram.com/p/1/2/",
            "https://www.instagram.com/p/1 2/", "https://www.instagram.com/p/" + "a" * 3000, "", None, 5,
            "https://www.instagram.com/share/", "https://www.instagram.com/share/a/b/", "https://www.instagram.com/share/p/1/2",
        ]:
            with self.subTest(url=url):
                self.assertEqual(self.ask(url), (400, {"error": "invalid_url"}))
        self.assertEqual(self.ask(body="{}")[0], 400)
        self.assertFalse(self.seen.exists())
        self.assertEqual(self.site.requests, [])

    def test_finds_the_post_behind_a_share_link(self):
        for link, asked, target in [
            ("https://www.instagram.com/share/BAx_1-z?igsh=1", "/share/BAx_1-z/", self.REEL + "?hvrq=1"),
            ("https://instagram.com/share/reel/BAx_1-z/", "/share/reel/BAx_1-z/", "https://instagram.com/reel/DgCTwqAClhW"),
            ("https://www.instagram.com/share/p/BAx_1-z", "/share/p/BAx_1-z/", "/reel/DgCTwqAClhW/"),
            ("https://www.instagram.com/share/BAx_1-z/", "/share/BAx_1-z/", "https://www.instagram.com/nat.geo_1/reel/DgCTwqAClhW/"),
        ]:
            with self.subTest(link=link):
                self.site.requests.clear()
                self.site.answer = 302, {"Location": target}, b"", 0
                self.assertEqual(self.ask(link), (200, self.FOUND))
                self.assertEqual(json.loads(self.seen.read_text())["argv"][-2:], ["--", self.REEL])
                [(path, headers)] = self.site.requests
                self.assertEqual((path, headers["Host"]), (asked, "www.instagram.com"))
                # A browser would get a page that finds the post with a script.
                self.assertNotIn("Mozilla", headers["User-Agent"])
                self.assertNotIn("Cookie", headers)

    def test_share_links_that_lead_to_no_post(self):
        share = "https://www.instagram.com/share/BAx_1-z/"
        failed = lambda detail: {"error": "lookup_failed", "detail": detail}
        for name, answer, expected in [
            ("unknown", (200, {}, b"<html>", 0), {"error": "not_a_post"}),
            ("gone", (404, {}, b"", 0), {"error": "not_a_post"}),
            ("a profile", (302, {"Location": "https://www.instagram.com/natgeo/"}, b"", 0), {"error": "not_a_post"}),
            ("another share link", (302, {"Location": share}, b"", 0), {"error": "not_a_post"}),
            ("another site", (302, {"Location": "https://evil.example/reel/DgCTwqAClhW/"}, b"", 0), {"error": "not_a_post"}),
            ("a login", (302, {"Location": "https://www.instagram.com/accounts/login/?next=%2Freel%2FDgCTwqAClhW%2F"}, b"", 0),
             failed("share link was redirected to the login page")),
            ("too many requests", (429, {}, b"", 0), failed("share link could not be opened")),
            ("broken", (500, {}, b"", 0), failed("share link could not be opened")),
            ("slow", (302, {"Location": self.REEL}, b"", 1), failed("share link could not be opened")),
        ]:
            with self.subTest(name), patch.object(helper, "INSTAGRAM_SHARE_TIMEOUT", 0.3):
                self.site.answer = answer
                self.assertEqual(self.ask(share), (422, expected))
        self.assertFalse(self.seen.exists())
        self.assertTrue(helper.INSTAGRAM_LOCK.acquire(timeout=1))
        helper.INSTAGRAM_LOCK.release()

    def test_a_share_link_takes_no_longer_than_a_post(self):
        self.site.answer = 302, {"Location": self.REEL}, b"", 0.6
        self.yt_dlp(sleep=10)
        with patch.object(helper, "INSTAGRAM_TIMEOUT", 1):
            started = time.monotonic()
            self.assertEqual(self.ask("https://www.instagram.com/share/BAx_1-z/")[1]["detail"], "timeout")
        self.assertLess(time.monotonic() - started, 1.5)

    def test_explains_why_there_is_nothing(self):
        for name, settings, detail in [
            ("refused", {"stderr": "WARNING: noise\nERROR: [Instagram] 1: Instagram sent an empty media response.\n", "code": 1},
             "ERROR: [Instagram] 1: Instagram sent an empty media response."),
            ("no reason", {"code": 1}, "no error line"),
            ("nothing", {}, "unusable output"),
            ("not JSON", {"stdout": "<html>"}, "unusable output"),
            ("null", {"stdout": "null"}, "unusable output"),
            ("odd entries", {"stdout": '{"entries": [5]}'}, "unusable output"),
            ("odd formats", {"stdout": '{"formats": 5}'}, "unusable output"),
        ]:
            with self.subTest(name):
                self.yt_dlp(**settings)
                self.assertEqual(self.ask(), (422, {"error": "lookup_failed", "detail": detail}))

    def test_stops_a_lookup_that_hangs(self):
        self.yt_dlp(sleep=10)
        with patch.object(helper, "INSTAGRAM_TIMEOUT", 0.5):
            started = time.monotonic()
            self.assertEqual(self.ask(), (422, {"error": "lookup_failed", "detail": "timeout"}))
        self.assertLess(time.monotonic() - started, 3)

    def test_runs_one_lookup_at_a_time_next_to_other_work(self):
        self.yt_dlp(stdout=json.dumps(self.VIDEO), sleep=1)
        first = []
        thread = threading.Thread(target=lambda: first.append(self.ask()[0]))
        thread.start()
        deadline = time.monotonic() + 5
        while not self.seen.exists() and time.monotonic() < deadline:
            time.sleep(0.01)
        self.assertTrue(helper.FACEBOOK_LOCK.acquire(blocking=False))
        helper.FACEBOOK_LOCK.release()
        with patch.object(helper, "INSTAGRAM_WAIT", 0.1):
            self.assertEqual(self.ask(), (429, {"error": "busy"}))
        thread.join()
        self.assertEqual(first, [200])
        self.assertEqual(self.ask()[0], 200)


class BilibiliTest(unittest.TestCase):
    VIDEO = "https://api.bilibili.com/x/web-interface/wbi/view?bvid=BV1Ak8Q6hECg"

    def setUp(self):
        self.bilibili = fake_site(self)
        self.answers(b'{"code":0}')
        self.server = serve(self, helper.Server(("127.0.0.1", 0), helper.Handler))

    def answers(self, body, status=200, headers={}, sleep=0):
        self.bilibili.answer = status, headers, body, sleep

    def ask(self, url=VIDEO, headers={}, token=TOKEN, body=None):
        connection = http.client.HTTPConnection(*self.server.server_address, timeout=20)
        self.addCleanup(connection.close)
        connection.request("POST", "/bilibili", body=json.dumps({"url": url, "headers": headers}) if body is None else body,
                           headers={"Authorization": f"Bearer {token}"})
        response = connection.getresponse()
        return response.status, response.headers, response.read()

    def test_returns_the_answer_unchanged(self):
        self.answers('{"title":"知更鸟"}\n'.encode())
        status, headers, body = self.ask(headers={"Cookie": "SESSDATA=secret", "User-Agent": "Browser", "Host": "elsewhere"})
        self.assertEqual((status, headers["Upstream-Status"], headers["Upstream-Location"]), (200, "200", None))
        self.assertEqual(body, '{"title":"知更鸟"}\n'.encode())
        path, sent = self.bilibili.requests[0]
        self.assertEqual(path, "/x/web-interface/wbi/view?bvid=BV1Ak8Q6hECg")
        self.assertEqual((sent["Host"], sent["Cookie"], sent["User-Agent"]), ("api.bilibili.com", "SESSDATA=secret", "Browser"))

    def test_leaves_refusals_and_redirects_to_hararest(self):
        self.answers(b"<html>blocked</html>", status=412)
        status, headers, body = self.ask()
        self.assertEqual((status, headers["Upstream-Status"], body), (200, "412", b"<html>blocked</html>"))
        self.answers(b"", status=302, headers={"Location": "http://127.0.0.1/private"})
        status, headers, _ = self.ask("https://www.bilibili.com/read/cv1")
        self.assertEqual((status, headers["Upstream-Status"], headers["Upstream-Location"]), (200, "302", "http://127.0.0.1/private"))
        self.assertEqual(len(self.bilibili.requests), 2)

    def test_opens_nothing_but_bilibili(self):
        self.assertEqual(self.ask(token="x" * 43)[0], 401)
        for url in ["http://www.bilibili.com/opus/1", "https://192.168.0.5/", "https://bilibili.com.evil.example/",
                    "https://evilbilibili.com/", "https://user:pass@www.bilibili.com/", "https://www.bilibili.com:8443/",
                    "https://www.facebook.com/reel/1/", "file:///etc/passwd", "https://www.bilibili.com/" + "a" * 3000, None]:
            with self.subTest(url=url):
                self.assertEqual(self.ask(url)[0], 400)
        for body in ["", "[]", "{}", json.dumps({"url": self.VIDEO}), json.dumps({"url": self.VIDEO, "headers": "x"}),
                     json.dumps({"url": self.VIDEO, "headers": {"Cookie": 5}})]:
            with self.subTest(body=body):
                self.assertEqual(self.ask(body=body)[0], 400)
        self.assertEqual(self.bilibili.requests, [])

    def test_reports_what_cannot_be_fetched(self):
        with self.subTest("header with a line break"):
            self.assertEqual(self.ask(headers={"Cookie": "a\r\nX-Injected: 1"})[0], 502)
        with self.subTest("address with a space"):
            self.assertEqual(self.ask("https://www.bilibili.com/opus/1 HTTP/1.1")[0], 502)
        with self.subTest("too large"), patch.object(helper, "MAX_BILIBILI_BYTES", 100):
            self.answers(b"x" * 101)
            self.assertEqual(self.ask()[0], 502)
        with self.subTest("too slow"), patch.object(helper, "BILIBILI_TIMEOUT", 0.2):
            self.answers(b"{}", sleep=2)
            started = time.monotonic()
            self.assertEqual(self.ask()[0], 502)
            self.assertLess(time.monotonic() - started, 1.5)

    def test_answers_a_few_requests_at_once(self):
        self.answers(b"{}", sleep=1)
        with patch.object(helper, "BILIBILI_SLOTS", threading.BoundedSemaphore(2)), patch.object(helper, "BILIBILI_WAIT", 0.1):
            found = []
            threads = [threading.Thread(target=lambda: found.append(self.ask()[0])) for _ in range(3)]
            for thread in threads:
                thread.start()
            for thread in threads:
                thread.join()
            self.assertEqual(sorted(found), [200, 200, 429])
            self.assertEqual(self.ask()[0], 200)


if __name__ == "__main__":
    unittest.main()
