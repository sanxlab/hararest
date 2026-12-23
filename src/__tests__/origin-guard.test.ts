import express from 'express';
import supertest from 'supertest';
import { cloudflareOnly } from '../middlewares/originGuard';
import { errorHandler } from '../middlewares/error.middleware';

// With one trusted hop, req.ip is the address that connected to Heroku: a
// Cloudflare edge when the request came through api.oohara.dev, or the direct
// client when someone reached the herokuapp.com origin straight away.
function guarded(enabled: boolean) {
  const app = express();
  app.set('trust proxy', 1);
  app.use(cloudflareOnly(enabled));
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
