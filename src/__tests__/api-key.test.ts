import type { Express } from 'express';
import supertest from 'supertest';
import { createApiKeyAuth, parseApiKeys } from '../middlewares/apikey.middleware';

const KEY = 'k'.repeat(40);
const NEXT_KEY = 'n'.repeat(48);
const JOB = '/api/jobs/' + 'a'.repeat(48);

describe('parseApiKeys', () => {
  it('accepts comma-separated keys of at least 32 characters', () => {
    expect(parseApiKeys(` ${KEY} , ${NEXT_KEY} ,`)).toEqual([KEY, NEXT_KEY]);
    expect(parseApiKeys(undefined)).toEqual([]);
    expect(parseApiKeys('  ')).toEqual([]);
  });

  it('rejects short keys or keys containing whitespace', () => {
    expect(() => parseApiKeys('short')).toThrow('API_KEYS');
    expect(() => parseApiKeys(`${KEY.slice(0, 20)} ${KEY.slice(20)}x`)).toThrow('API_KEYS');
  });
});

describe('startup configuration', () => {
  beforeEach(() => {
    jest.doMock('dotenv', () => ({ config: jest.fn() }));
  });
  afterEach(() => {
    jest.dontMock('dotenv');
    jest.restoreAllMocks();
  });

  function loadKeys(nodeEnv: string, keys?: string) {
    const env: NodeJS.ProcessEnv = { ...process.env, NODE_ENV: nodeEnv, API_KEYS: keys };
    if (keys === undefined) delete env.API_KEYS;
    jest.replaceProperty(process, 'env', env);
    let result: string[] = [];
    jest.isolateModules(() => {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      result = require('../config/default').config.apiKeys;
    });
    return result;
  }

  it.each([undefined, '', '  ', ', ,', 'short'])('rejects invalid production keys (%p)', (keys) => {
    expect(() => loadKeys('production', keys)).toThrow('API_KEYS');
  });

  it('allows production key rotation', () => {
    expect(loadKeys('production', `${KEY},${NEXT_KEY}`)).toEqual([KEY, NEXT_KEY]);
  });

  it.each(['development', 'test'])('allows empty keys in %s', (mode) => {
    expect(loadKeys(mode, '')).toEqual([]);
  });
});

describe('createApiKeyAuth', () => {
  it('lets every request through while no key is configured', () => {
    const next = jest.fn();
    createApiKeyAuth([])({ get: () => undefined } as never, {} as never, next);
    expect(next).toHaveBeenCalledWith();
  });
});

describe('application with API_KEYS', () => {
  let app: Express;
  const previous = process.env.API_KEYS;

  beforeAll(() => {
    process.env.API_KEYS = `${KEY},${NEXT_KEY}`;
    jest.isolateModules(() => {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      app = require('../app').default;
    });
  });

  afterAll(() => {
    if (previous === undefined) delete process.env.API_KEYS;
    else process.env.API_KEYS = previous;
  });

  it('rejects /api requests without a key, before any route work', async () => {
    const response = await supertest(app).get('/api/youtube/search');
    expect(response.status).toBe(401);
    expect(response.body).toMatchObject({ status: 'fail' });
    expect((await supertest(app).get(JOB)).status).toBe(401);
    expect((await supertest(app).post('/api/youtube/jobs').send({})).status).toBe(401);
  });

  it('rejects a wrong key and ignores keys passed in the query string', async () => {
    expect((await supertest(app).get(JOB).set('X-API-Key', 'x'.repeat(40))).status).toBe(401);
    expect((await supertest(app).get(`${JOB}?api_key=${KEY}`)).status).toBe(401);
  });

  it('accepts any configured key, so keys can be rotated', async () => {
    expect((await supertest(app).get(JOB).set('X-API-Key', KEY)).status).toBe(410);
    expect((await supertest(app).get(JOB).set('X-API-Key', NEXT_KEY)).status).toBe(410);
    const search = await supertest(app).get('/api/youtube/search').set('X-API-Key', KEY);
    expect(search.status).toBe(400);
  });

  it('keeps health, the player page and the RPG gateway reachable without a key', async () => {
    expect((await supertest(app).get('/health')).status).toBe(200);
    expect((await supertest(app).get('/player/' + 'b'.repeat(48))).status).toBe(410);
    expect((await supertest(app).get('/rpg/api/profile')).status).not.toBe(401);
  });
});
