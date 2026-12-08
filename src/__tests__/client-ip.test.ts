import express from 'express';
import rateLimit from 'express-rate-limit';
import supertest from 'supertest';
import { clientIp, clientRateLimitKey, isCloudflareIp } from '../utils/clientIp';

// Heroku's router appends the address that connected to it, so with one
// trusted hop req.ip is that address: a Cloudflare edge, or a direct client.
function ipApp() {
  const app = express();
  app.set('trust proxy', 1);
  app.get('/ip', (req, res) => {
    res.json({ ip: clientIp(req) });
  });
  return app;
}

const viaCloudflare = (client: string, edge = '172.64.1.2') => ({
  'X-Forwarded-For': `${client}, ${edge}`,
  'CF-Connecting-IP': client,
});

it('recognizes the published Cloudflare ranges only', () => {
  expect(isCloudflareIp('173.245.48.1')).toBe(true);
  expect(isCloudflareIp('104.21.71.245')).toBe(true);
  expect(isCloudflareIp('2606:4700::6810:1')).toBe(true);
  expect(isCloudflareIp('::ffff:172.67.172.102')).toBe(true);
  expect(isCloudflareIp('8.8.8.8')).toBe(false);
  expect(isCloudflareIp('2001:4860::8888')).toBe(false);
  expect(isCloudflareIp('not-an-ip')).toBe(false);
  expect(isCloudflareIp(undefined)).toBe(false);
});

it('uses CF-Connecting-IP when the trusted hop is a Cloudflare edge', async () => {
  const response = await supertest(ipApp()).get('/ip').set(viaCloudflare('198.51.100.7'));
  expect(response.body.ip).toBe('198.51.100.7');
});

it('ignores CF-Connecting-IP on a direct request to the Heroku domain', async () => {
  // The router appends the real peer, so a forged header cannot pick the key.
  const response = await supertest(ipApp())
    .get('/ip')
    .set({ 'X-Forwarded-For': '8.8.4.4', 'CF-Connecting-IP': '198.51.100.7' });
  expect(response.body.ip).toBe('8.8.4.4');
});

it('ignores a forged Cloudflare address earlier in X-Forwarded-For', async () => {
  const response = await supertest(ipApp())
    .get('/ip')
    .set({ 'X-Forwarded-For': '172.64.1.2, 8.8.4.4', 'CF-Connecting-IP': '198.51.100.7' });
  expect(response.body.ip).toBe('8.8.4.4');
});

it('falls back to the Cloudflare edge when CF-Connecting-IP is not an IP', async () => {
  const response = await supertest(ipApp())
    .get('/ip')
    .set({ 'X-Forwarded-For': '198.51.100.7, 172.64.1.2', 'CF-Connecting-IP': 'not-an-ip' });
  expect(response.body.ip).toBe('172.64.1.2');
});

it('gives every Cloudflare client one bucket regardless of the edge it uses', async () => {
  const app = express();
  app.set('trust proxy', 1);
  app.get(
    '/limited',
    rateLimit({ windowMs: 60_000, limit: 1, keyGenerator: clientRateLimitKey }),
    (_req, res) => {
      res.sendStatus(204);
    },
  );
  const request = supertest(app);
  expect((await request.get('/limited').set(viaCloudflare('198.51.100.7', '172.64.1.2'))).status).toBe(204);
  expect((await request.get('/limited').set(viaCloudflare('198.51.100.7', '104.16.9.9'))).status).toBe(429);
  expect((await request.get('/limited').set(viaCloudflare('203.0.113.8', '172.64.1.2'))).status).toBe(204);
});
