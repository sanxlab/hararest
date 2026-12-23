"""Offline tests for the Facebook lookup on the private home helper."""

import base64
import http.client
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


def page(*stories, story_id=""):
    """A logged-in Facebook page: every story sits in its own JSON script."""
    scripts = [{"require": [{"result": {"data": {"node": story}}}]} for story in stories]
    scripts.append({"route": {"props": {"storyID": story_id}}})
    return "<html>" + "".join(
        f'<script type="application/json" data-sjs>{json.dumps(script)}</script>' for script in scripts
    ) + '<script type="application/json">broken</script></html>'


FEED = {"post_id": "1178281638463102", "attachments": [video("1519268287058055")]}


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
        }.items():
            patcher = patch.object(helper, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        self.yt_dlp(stdout=json.dumps(DUMP))
        self.server = helper.Server(("127.0.0.1", 0), helper.Handler)
        thread = threading.Thread(target=self.server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(thread.join)
        self.addCleanup(self.server.server_close)
        self.addCleanup(self.server.shutdown)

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
        status, body = self.request(body=json.dumps({"url": url}))
        value = json.loads(body)
        return [item["format_id"] for item in value["formats"]] if status == 200 else (status, value)

    # The page of a logged-in account also carries its news feed, and yt-dlp
    # returns a video from there when the post itself has none.
    NONE = (422, {"error": "lookup_failed", "detail": "No video found in this post"})

    def test_never_returns_a_video_from_the_news_feed(self):
        photo = {"post_id": "3233190670208056", "attached_story": {"attachments": [{"media": {"__typename": "Photo", "id": "1"}}]}}
        self.assertEqual(self.lookup(POST, page(photo, FEED), "1519268287058055"), self.NONE)
        self.assertEqual(self.lookup(POST, page(FEED), "1519268287058055"), self.NONE)
        self.assertEqual(self.lookup(POST, "", "1519268287058055"), self.NONE)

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


if __name__ == "__main__":
    unittest.main()
