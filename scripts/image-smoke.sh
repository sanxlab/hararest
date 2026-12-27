#!/bin/sh
# Runs an image the way Heroku does, as an unknown user on a port of its
# choice, and checks that it works: image-smoke.sh <image>
set -eu
docker=${DOCKER:-docker}
image=$1
name=hararest-smoke
key=$(openssl rand -hex 32)
cookies=$(printf '# Netscape HTTP Cookie File\n.youtube.com\tTRUE\t/\tTRUE\t2147483647\tfixture\tci-only\n' | base64 -w0)

# Without an entry point, Heroku lets a shell run the command.
if [ "$("$docker" image inspect --format '{{len .Config.Entrypoint}}' "$image")" = 0 ]; then
  set -- --entrypoint /bin/sh "$image" -c "$("$docker" image inspect --format '{{join .Config.Cmd " "}}' "$image")"
fi

trap '"$docker" rm --force "$name" >/dev/null 2>&1 || true' EXIT
"$docker" run --detach --init --name "$name" --user 12345:12345 --memory 512m \
  --env PORT=18080 --env API_KEYS="$key" --env TRUST_PROXY_HOPS=1 --env YTDLP_COOKIES_BASE64="$cookies" "$@" >/dev/null

if ! "$docker" exec --interactive "$name" /opt/media-fallback/bin/python - <<'PY'
import base64, glob, json, os, stat, struct, time, urllib.error, urllib.request

KEY = {'X-API-Key': os.environ['API_KEYS']}

def ask(path, body=None, headers=KEY, kind='application/json'):
    request = urllib.request.Request('http://127.0.0.1:18080' + path, body, {**headers, 'Content-Type': kind})
    try:
        with urllib.request.urlopen(request, timeout=30) as answer:
            return answer.status, answer.read()
    except urllib.error.HTTPError as error:
        return error.code, error.read()

def expect(what, got, want):
    assert got == want, f'{what}: {got!r}, not {want!r}'

for _ in range(60):
    try:
        ask('/health')
        break
    except OSError:
        time.sleep(0.5)
expect('health', ask('/health')[0], 200)
expect('a request without a key', ask('/api/youtube/search?q=a', headers={})[0], 401)
expect('the RPG website', ask('/rpg/')[0], 200)
expect('an address that only looks like YouTube', ask('/api/youtube/info?url=http://youtube.com%5C@127.0.0.1/a')[0], 400)

files = glob.glob('/tmp/hararest-cookies-*/*')
expect('files with cookies', len(files), 1)
expect('their permissions', oct(stat.S_IMODE(os.stat(files[0]).st_mode)), '0o600')
assert 'ci-only' in open(files[0]).read(), 'the cookies are missing'

status, body = ask('/api/quote/generate', json.dumps({
    'type': 'quote', 'format': 'png', 'backgroundColor': '#FFFFFF', 'width': 512, 'height': 512, 'scale': 2,
    'messages': [{'from': {'id': 123, 'name': '~ おおはら ことね'}, 'text': 'Selamat pagi semuanya 🫪 🫫'}],
}).encode())
expect('a quote', status, 200)
picture = base64.b64decode(json.loads(body)['result']['image'])
expect('its format', picture[:8], b'\x89PNG\r\n\x1a\n')
width, height = struct.unpack('>II', picture[16:24])
assert width == 512 and 100 < height <= 512, f'the quote has {width} x {height} pixels'

status, body = ask('/api/ocr', picture, kind='image/png')
expect('OCR', status, 200)
assert 'Selamat pagi' in json.loads(body)['data']['text'], f'OCR read {body!r}'
print('The image works:', width, 'x', height, 'pixels')
PY
then
  "$docker" logs "$name"
  exit 1
fi

# Heroku stops all processes at once. A shell around the server would end the
# container before the server has answered its last requests.
"$docker" exec "$name" sh -c 'kill -TERM -1' || true
code=$(timeout 30 "$docker" wait "$name")
[ "$code" = 0 ] || { "$docker" logs "$name"; echo "The server ended with $code"; exit 1; }
