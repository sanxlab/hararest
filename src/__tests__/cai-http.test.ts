import { CaiHttp } from '../modules/cai/cai.http';
import { CaiError } from '../modules/cai/cai.types';

const TOKEN = 'b'.repeat(40);

type Call = { url: string; init: RequestInit };

function fakeFetch(respond: (url: string, init: RequestInit) => Response | Promise<Response>) {
  const calls: Call[] = [];
  const fetchImpl = (async (input: string | URL | Request, init: RequestInit = {}) => {
    const url = String(input);
    calls.push({ url, init });
    return respond(url, init);
  }) as typeof fetch;
  return { calls, fetchImpl };
}

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

async function expectCaiError(promise: Promise<unknown>, code: string) {
  const error = await promise.then(() => undefined, (caught: unknown) => caught);
  expect(error).toBeInstanceOf(CaiError);
  expect(error).toMatchObject({ code });
}

it('normalizes search results and caps them at limit', async () => {
  const { calls, fetchImpl } = fakeFetch(() => json({
    characters: [
      { external_id: 'id-1', participant__name: 'Satoru Gojo', user__username: 'xyz', participant__num_interactions: '12000000', title: 'The strongest' },
      { external_id: 'id-2', name: 'Gojo', author_info: { username: 'abc' }, num_interactions: 3 },
      { external_id: 'id-3', name: 'Extra' },
    ],
  }));
  const http = new CaiHttp({ token: TOKEN, fetchImpl, base: 'https://cai.test' });
  const characters = await http.search('gojo', 2);
  expect(characters).toEqual([
    { id: 'id-1', name: 'Satoru Gojo', title: 'The strongest', author: 'xyz', interactions: 12_000_000 },
    { id: 'id-2', name: 'Gojo', title: '', author: 'abc', interactions: 3 },
  ]);
  const url = new URL(calls[0].url);
  expect(url.pathname).toBe('/search/v1/character');
  expect(url.searchParams.get('query')).toBe('gojo');
});

it('lists recommended characters from the feed when the query is empty', async () => {
  // c.ai's search returns nothing without a query; the home feed is the trending list.
  const { calls, fetchImpl } = fakeFetch(() => json({
    contents: [
      { character_item: { external_id: 'f-1', participant__name: 'Wayne West', user__username: 'w', participant__num_interactions: 5, title: 'Hi' } },
      { banner: {} },
      { character_item: { external_id: 'f-2', name: 'Mel' } },
      { character_item: { external_id: 'f-3', name: 'Extra' } },
    ],
  }));
  const http = new CaiHttp({ token: TOKEN, fetchImpl, base: 'https://cai.test', feedBase: 'https://feed.test' });
  await expect(http.search('', 2)).resolves.toEqual([
    { id: 'f-1', name: 'Wayne West', title: 'Hi', author: 'w', interactions: 5 },
    { id: 'f-2', name: 'Mel', title: '', author: '', interactions: 0 },
  ]);
  expect(calls[0].url).toBe('https://feed.test/api/feed/recommended');
  expect(calls[0].init.method).toBe('POST');
  expect(JSON.parse(String(calls[0].init.body)).page_size).toBeGreaterThanOrEqual(2);
});

it('sends the token only in the Authorization header', async () => {
  const { calls, fetchImpl } = fakeFetch(() => json({ characters: [] }));
  const http = new CaiHttp({ token: TOKEN, fetchImpl, base: 'https://cai.test' });
  await http.search('gojo', 10);
  const headers = new Headers(calls[0].init.headers);
  expect(headers.get('authorization')).toBe(`Token ${TOKEN}`);
  expect(calls[0].url).not.toContain(TOKEN);
  expect(String(calls[0].init.body ?? '')).not.toContain(TOKEN);
});

it('caches the account after the first call', async () => {
  const { calls, fetchImpl } = fakeFetch(() => json({ user: { user: { id: 42, name: '', username: 'hara' } } }));
  const http = new CaiHttp({ token: TOKEN, fetchImpl, base: 'https://cai.test' });
  await expect(http.account()).resolves.toEqual({ id: '42', name: 'hara' });
  await expect(http.account()).resolves.toEqual({ id: '42', name: 'hara' });
  expect(calls).toHaveLength(1);
  expect(new URL(calls[0].url).pathname).toBe('/user/');
});

it('reads a character name from get_character_info', async () => {
  const { calls, fetchImpl } = fakeFetch(() => json({ character: { external_id: 'id-1', name: 'Satoru Gojo' } }));
  const http = new CaiHttp({ token: TOKEN, fetchImpl, base: 'https://cai.test' });
  await expect(http.characterName('id-1')).resolves.toBe('Satoru Gojo');
  expect(calls[0].init.method).toBe('POST');
  expect(JSON.parse(String(calls[0].init.body))).toEqual({ external_id: 'id-1' });
});

it('maps 401 to account, 429 to rate_limited, 500 to unavailable', async () => {
  for (const [status, code] of [[401, 'account'], [403, 'account'], [429, 'rate_limited'], [500, 'unavailable']] as const) {
    const { fetchImpl } = fakeFetch(() => json({ error: 'no' }, status));
    const http = new CaiHttp({ token: TOKEN, fetchImpl, base: 'https://cai.test' });
    await expectCaiError(http.search('gojo', 10), code);
  }
});

it('retries a network error once', async () => {
  let attempts = 0;
  const { fetchImpl } = fakeFetch(() => {
    attempts++;
    if (attempts === 1) throw new TypeError('fetch failed');
    return json({ characters: [] });
  });
  const http = new CaiHttp({ token: TOKEN, fetchImpl, base: 'https://cai.test' });
  await expect(http.search('gojo', 10)).resolves.toEqual([]);
  expect(attempts).toBe(2);

  attempts = 0;
  const failing = fakeFetch(() => { attempts++; throw new TypeError('fetch failed'); });
  await expectCaiError(new CaiHttp({ token: TOKEN, fetchImpl: failing.fetchImpl, base: 'https://cai.test' }).search('x', 1), 'unavailable');
  expect(attempts).toBe(2);
});
