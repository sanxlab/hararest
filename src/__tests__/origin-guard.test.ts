import express from 'express';
import supertest from 'supertest';
import { cloudflareOnly } from '../middlewares/originGuard';
import { errorHandler } from '../middlewares/error.middleware';

// With one trusted hop, req.ip is the address that connected to Heroku: a
// Cloudflare edge when the request came through api.oohara.dev, or the direct
// client when someone reached the herokuapp.com origin straight away.
function guarded(enabled: boolean, secrets: string[] = []) {
  const app = express();
  app.set('trust proxy', 1);
  app.use(cloudflareOnly(enabled, secrets));
  app.get('/health', (_req, res) => res.json({ ok: true }));
  app.get('/', (_req, res) => res.send('root'));
  app.get('/api/thing', (_req, res) => res.json({ ok: true }));
  app.use(errorHandler);
  return app;
}

const viaCloudflare = (client: string, edge = '172.64.1.2') => ({
  'X-Forwarded-For': `${client}, ${edge}`,
  'CF-Connecting-IP': client,
});
const direct = (client: string) => ({ 'X-Forwarded-For': client });

describe('Cloudflare-only origin guard', () => {
  it('lets a request that came through a Cloudflare edge reach the app', async () => {
    for (const edge of ['172.64.1.2', '104.16.9.9', '2606:4700::6810:1']) {
      const response = await supertest(guarded(true)).get('/api/thing').set(viaCloudflare('198.51.100.7', edge));
      expect(response.status).toBe(200);
    }
  });

  it('refuses a request made straight to the origin', async () => {
    for (const path of ['/', '/api/thing']) {
      const response = await supertest(guarded(true)).get(path).set(direct('8.8.4.4'));
      expect(response.status).toBe(403);
    }
  });

  it('cannot be fooled by a forged Cloudflare header on a direct request', async () => {
    // The real peer the router recorded is 8.8.4.4; the header is ignored.
    const response = await supertest(guarded(true)).get('/api/thing')
      .set({ 'X-Forwarded-For': '8.8.4.4', 'CF-Connecting-IP': '198.51.100.7', 'CF-Ray': 'fake' });
    expect(response.status).toBe(403);
  });

  it('cannot be fooled by a Cloudflare address placed earlier in the chain', async () => {
    const response = await supertest(guarded(true)).get('/api/thing')
      .set({ 'X-Forwarded-For': '172.64.1.2, 8.8.4.4' });
    expect(response.status).toBe(403);
  });

  it('still answers /health straight from the origin, so uptime checks never break', async () => {
    const response = await supertest(guarded(true)).get('/health').set(direct('8.8.4.4'));
    expect(response.status).toBe(200);
  });

  it('does nothing when disabled, so local and container runs are not blocked', async () => {
    for (const path of ['/', '/api/thing']) {
      const response = await supertest(guarded(false)).get(path).set(direct('8.8.4.4'));
      expect(response.status).toBe(200);
    }
  });
});

// Any Cloudflare customer can point a zone or Worker at the origin, so an edge
// address alone does not prove the request came through our own zone.
describe('Cloudflare origin secret', () => {
  const SECRET = 'a'.repeat(64);
  const NEXT_SECRET = 'b'.repeat(64);
  const get = (secrets: string[], headers: Record<string, string>, path = '/api/thing', enabled = true) =>
    supertest(guarded(enabled, secrets)).get(path).set(headers);
  const edge = viaCloudflare('198.51.100.7');

  it('serves a Cloudflare request that carries the secret', async () => {
    expect((await get([SECRET], { ...edge, 'X-Origin-Secret': SECRET })).status).toBe(200);
  });

  it.each([
    ['is missing', {}],
    ['is empty', { 'X-Origin-Secret': '' }],
    ['is wrong', { 'X-Origin-Secret': NEXT_SECRET }],
    ['is only a prefix', { 'X-Origin-Secret': SECRET.slice(0, 32) }],
    ['is sent twice in one header', { 'X-Origin-Secret': `${SECRET}, ${SECRET}` }],
  ])('refuses another Cloudflare zone when the secret %s', async (_case, headers) => {
    for (const path of ['/', '/api/thing']) {
      const response = await get([SECRET], { ...edge, ...headers }, path);
      expect(response.status).toBe(403);
      expect(JSON.stringify(response.body)).not.toContain(SECRET);
    }
  });

  it('still refuses a direct request that knows the secret', async () => {
    expect((await get([SECRET], { ...direct('8.8.4.4'), 'X-Origin-Secret': SECRET })).status).toBe(403);
  });

  it('accepts either secret while rotating', async () => {
    for (const secret of [SECRET, NEXT_SECRET]) {
      expect((await get([SECRET, NEXT_SECRET], { ...edge, 'X-Origin-Secret': secret })).status).toBe(200);
    }
  });

  it('keeps /health open without the secret', async () => {
    expect((await get([SECRET], direct('8.8.4.4'), '/health')).status).toBe(200);
  });

  it('is lifted together with the lock, so one variable turns everything off', async () => {
    expect((await get([SECRET], direct('8.8.4.4'), '/api/thing', false)).status).toBe(200);
  });
});

describe('CLOUDFLARE_ORIGIN_SECRET configuration', () => {
  beforeEach(() => { jest.doMock('dotenv', () => ({ config: jest.fn() })); });
  afterEach(() => { jest.dontMock('dotenv'); jest.restoreAllMocks(); });

  function load(value?: string): string[] {
    const env: NodeJS.ProcessEnv = { ...process.env, CLOUDFLARE_ORIGIN_SECRET: value };
    if (value === undefined) delete env.CLOUDFLARE_ORIGIN_SECRET;
    jest.replaceProperty(process, 'env', env);
    let result: string[] = [];
    jest.isolateModules(() => {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      result = require('../config/default').config.originSecrets;
    });
    return result;
  }

  it('is optional', () => {
    expect(load()).toEqual([]);
    expect(load('')).toEqual([]);
  });

  it('reads a comma-separated list', () => {
    expect(load(`${'a'.repeat(64)}, ${'b'.repeat(64)}`)).toEqual(['a'.repeat(64), 'b'.repeat(64)]);
  });

  it('names the variable, not the value, when a secret is too weak', () => {
    let message = '';
    try { load('hunter2-short'); } catch (error) { message = (error as Error).message; }
    expect(message).toContain('CLOUDFLARE_ORIGIN_SECRET');
    expect(message).not.toContain('hunter2');
  });
});
