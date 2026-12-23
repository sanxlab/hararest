import { createServer, Server } from 'node:http';
import { AddressInfo } from 'node:net';
import { WebSocket } from 'ws';
import { PlayerService } from '../modules/player/player.service';
import { attachPlayerWebSocket } from '../modules/player/player.websocket';
import { createOriginCheck } from '../middlewares/originGuard';

// The player socket upgrades outside Express, so it carries its own copy of the
// Cloudflare-only rule. The rightmost X-Forwarded-For entry is the address that
// reached Heroku, exactly as req.ip would be with one trusted hop.
describe('Player WebSocket origin lock', () => {
  let server: Server;
  let close: () => void;
  let base: string;

  const connect = (headers: Record<string, string>) =>
    new Promise<number | 'open'>((resolve, reject) => {
      const ws = new WebSocket(`${base}/ws/player/${'a'.repeat(48)}`, { headers });
      ws.on('error', () => {});
      ws.on('open', () => { ws.terminate(); resolve('open'); });
      ws.on('unexpected-response', (_req, res) => { res.resume(); ws.terminate(); resolve(res.statusCode || 0); });
      setTimeout(() => reject(new Error('no response')), 4000);
    });

  const SECRET = 'a'.repeat(64);
  const listen = (secrets: string[], done: () => void) => {
    const youtube = { search: jest.fn(), getInfo: jest.fn(), downloadAudio: jest.fn() };
    close = attachPlayerWebSocket(server = createServer(), new PlayerService(youtube, 'https://api.example.com'), createOriginCheck(true, secrets));
    server.listen(0, () => { base = `ws://127.0.0.1:${(server.address() as AddressInfo).port}`; done(); });
  };
  beforeEach((done) => listen([], done));
  afterEach((done) => { close(); server.close(() => done()); });

  it('refuses an upgrade made straight to the origin', async () => {
    expect(await connect({ 'x-forwarded-for': '8.8.4.4' })).toBe(403);
  });

  it('refuses an upgrade with no forwarding chain', async () => {
    expect(await connect({})).toBe(403);
  });

  it('is not fooled by a forged Cloudflare address earlier in the chain', async () => {
    expect(await connect({ 'x-forwarded-for': '172.64.1.2, 8.8.4.4' })).toBe(403);
  });

  it('lets a Cloudflare-forwarded upgrade through to the session check (410 for an unknown id)', async () => {
    expect(await connect({ 'x-forwarded-for': '198.51.100.7, 172.64.1.2' })).toBe(410);
  });

  describe('with an origin secret', () => {
    const edge = { 'x-forwarded-for': '198.51.100.7, 172.64.1.2' };
    beforeEach((done) => { close(); server.close(() => listen([SECRET], done)); });

    it('refuses a Cloudflare upgrade without the right secret', async () => {
      expect(await connect(edge)).toBe(403);
      expect(await connect({ ...edge, 'x-origin-secret': 'b'.repeat(64) })).toBe(403);
    });

    it('refuses a direct upgrade that knows the secret', async () => {
      expect(await connect({ 'x-forwarded-for': '8.8.4.4', 'x-origin-secret': SECRET })).toBe(403);
    });

    it('lets our own zone through to the session check', async () => {
      expect(await connect({ ...edge, 'x-origin-secret': SECRET })).toBe(410);
    });
  });
});
