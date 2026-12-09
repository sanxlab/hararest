import express, { Express } from 'express';
import supertest from 'supertest';
import { errorHandler } from '../middlewares/error.middleware';
import { JOB_LIMITS, JobService } from '../modules/jobs/jobs.service';
import { createCaiRouter } from '../modules/cai/cai.route';
import { CaiService } from '../modules/cai/cai.service';
import { CaiCharacter, CaiError, CaiOutcome } from '../modules/cai/cai.types';

const CHARACTER = 'character_1';
const CHAT = '0508820d-2346-4b7e-9a94-b26693e755a5';
const KEY = 'cai-test-key-0123456789';

type Fake = jest.Mocked<Pick<CaiService, 'search' | 'startChat' | 'send'>>;

let jobs: JobService;
let service: Fake;

function appWith(router: express.Router) {
  const app = express();
  app.use(express.json());
  app.use('/api/cai', router);
  app.get('/api/jobs/:id', (req, res) => res.json({ status: 'success', data: jobs.get(String(req.params.id)) }));
  app.use(errorHandler);
  return supertest(app);
}

async function finished(api: ReturnType<typeof appWith>, id: string) {
  for (let attempt = 0; attempt < 50; attempt++) {
    const response = await api.get(`/api/jobs/${id}`);
    if (response.body.data.state !== 'queued' && response.body.data.state !== 'processing') return response.body.data;
    await new Promise(resolve => setTimeout(resolve, 10));
  }
  throw new Error('job did not finish');
}

beforeEach(() => {
  jobs = new JobService({ ...JOB_LIMITS });
  service = { search: jest.fn(), startChat: jest.fn(), send: jest.fn() };
});

afterEach(async () => {
  await jobs.close();
  jest.restoreAllMocks();
});

it('returns 503 when CAI_TOKEN is not configured', async () => {
  const api = appWith(createCaiRouter(null, jobs));
  for (const response of [
    await api.get('/api/cai/characters?q=gojo'),
    await api.post('/api/cai/chats').set('Idempotency-Key', KEY).send({ characterId: CHARACTER }),
    await api.post(`/api/cai/chats/${CHAT}/messages`).set('Idempotency-Key', KEY).send({ characterId: CHARACTER, text: 'halo' }),
  ]) {
    expect(response.status).toBe(503);
    expect(response.body.message).toBe('Fitur c.ai belum dikonfigurasi.');
  }
});

it('searches characters synchronously', async () => {
  const characters: CaiCharacter[] = [{ id: CHARACTER, name: 'Gojo', title: '', author: 'xyz', interactions: 5 }];
  service.search.mockResolvedValue(characters);
  const api = appWith(createCaiRouter(service, jobs));
  const response = await api.get('/api/cai/characters?q=%20gojo%20');
  expect(response.status).toBe(200);
  expect(response.body).toEqual({ status: 'success', data: { characters } });
  expect(service.search).toHaveBeenCalledWith('gojo', 10);

  await api.get('/api/cai/characters?limit=3');
  expect(service.search).toHaveBeenLastCalledWith('', 3);
  expect((await api.get('/api/cai/characters?limit=11')).status).toBe(400);
  expect((await api.get('/api/cai/characters?limit=0')).status).toBe(400);
  expect((await api.get(`/api/cai/characters?q=${'x'.repeat(101)}`)).status).toBe(400);
});

it('submits chats and messages to the cai lane', async () => {
  const submit = jest.spyOn(jobs, 'submit');
  service.startChat.mockResolvedValue({ ok: true, value: { chatId: CHAT, characterName: 'Gojo', greeting: 'Yo' } });
  service.send.mockResolvedValue({ ok: true, value: { reply: 'Halo juga' } });
  const api = appWith(createCaiRouter(service, jobs));

  const chat = await api.post('/api/cai/chats').set('Idempotency-Key', KEY).send({ characterId: CHARACTER });
  expect(chat.status).toBe(202);
  expect(chat.headers.location).toBe(`/api/jobs/${chat.body.data.id}`);
  expect(submit).toHaveBeenLastCalledWith(expect.any(String), expect.any(Function), KEY, 'cai');
  expect((await finished(api, chat.body.data.id)).result.data).toEqual({ ok: true, value: { chatId: CHAT, characterName: 'Gojo', greeting: 'Yo' } });

  const messageKey = `${KEY}-message`;
  const message = await api.post(`/api/cai/chats/${CHAT}/messages`).set('Idempotency-Key', messageKey).send({ characterId: CHARACTER, text: ' halo ' });
  expect(message.status).toBe(202);
  expect(submit).toHaveBeenLastCalledWith(expect.any(String), expect.any(Function), messageKey, 'cai');
  const duplicate = await api.post(`/api/cai/chats/${CHAT}/messages`).set('Idempotency-Key', messageKey).send({ characterId: CHARACTER, text: ' halo ' });
  expect(duplicate.body.data.id).toBe(message.body.data.id);
  expect((await finished(api, message.body.data.id)).result.data).toEqual({ ok: true, value: { reply: 'Halo juga' } });
  expect(service.send).toHaveBeenCalledTimes(1);
  expect(service.send).toHaveBeenCalledWith(CHAT, CHARACTER, 'halo', expect.any(AbortSignal));
});

it('requires an Idempotency-Key for messages', async () => {
  const api = appWith(createCaiRouter(service, jobs));
  const response = await api.post(`/api/cai/chats/${CHAT}/messages`).send({ characterId: CHARACTER, text: 'halo' });
  expect(response.status).toBe(400);
  expect(service.send).not.toHaveBeenCalled();
});

it('rejects text over 2000 characters and malformed ids', async () => {
  const api = appWith(createCaiRouter(service, jobs));
  const send = (chat: string, body: object) => api.post(`/api/cai/chats/${chat}/messages`).set('Idempotency-Key', KEY).send(body);
  expect((await send(CHAT, { characterId: CHARACTER, text: 'x'.repeat(2001) })).status).toBe(400);
  expect((await send(CHAT, { characterId: CHARACTER, text: '   ' })).status).toBe(400);
  expect((await send(CHAT, { characterId: 'bad id!', text: 'halo' })).status).toBe(400);
  expect((await send('not-a-uuid', { characterId: CHARACTER, text: 'halo' })).status).toBe(400);
  expect((await api.post('/api/cai/chats').set('Idempotency-Key', KEY).send({ characterId: 'x' })).status).toBe(400);
  expect((await send(CHAT, { characterId: CHARACTER, text: 'x'.repeat(2000) })).status).toBe(202);
});

it('returns expected c.ai failures as job data, not failed jobs', async () => {
  const outcome: CaiOutcome<{ reply: string }> = { ok: false, code: 'timeout', message: 'Karakter tidak membalas tepat waktu. Coba kirim lagi.' };
  service.send.mockResolvedValue(outcome);
  const api = appWith(createCaiRouter(service, jobs));
  const response = await api.post(`/api/cai/chats/${CHAT}/messages`).set('Idempotency-Key', KEY).send({ characterId: CHARACTER, text: 'halo' });
  const job = await finished(api, response.body.data.id);
  expect(job.state).toBe('ready');
  expect(job.result.data).toEqual(outcome);
});

it('maps search failures to HTTP status', async () => {
  const rest = { search: jest.fn(), characterName: jest.fn(), account: jest.fn() };
  const caiService = new CaiService(rest, { createChat: jest.fn(), sendMessage: jest.fn(), close: jest.fn() });
  const api = appWith(createCaiRouter(caiService, jobs));
  for (const [code, status] of [['rate_limited', 429], ['account', 503], ['unavailable', 503], ['timeout', 504]] as const) {
    rest.search.mockRejectedValueOnce(new CaiError(code, 'secret upstream detail'));
    const response = await api.get('/api/cai/characters?q=gojo');
    expect(response.status).toBe(status);
    expect(JSON.stringify(response.body)).not.toContain('secret upstream detail');
  }
});

describe('CaiService', () => {
  const realtime = () => ({ createChat: jest.fn(), sendMessage: jest.fn(), close: jest.fn() });
  const http = () => ({ search: jest.fn(), characterName: jest.fn(), account: jest.fn() });

  it('returns fixed messages for every failure code', async () => {
    const messages = {
      chat_not_found: 'Obrolan tidak ditemukan di c.ai.',
      rate_limited: 'Karakter sedang sibuk melayani banyak orang. Coba lagi sebentar lagi.',
      timeout: 'Karakter tidak membalas tepat waktu. Coba kirim lagi.',
      filtered: 'Pesan ini ditolak filter c.ai. Coba kalimat lain.',
      account: 'Akun c.ai bot sedang bermasalah. Hubungi owner.',
      unavailable: 'c.ai sedang tidak tersedia. Coba lagi nanti.',
    } as const;
    for (const [code, message] of Object.entries(messages)) {
      const socket = realtime();
      socket.sendMessage.mockRejectedValue(new CaiError(code as keyof typeof messages, 'detail'));
      const caiService = new CaiService(http(), socket);
      await expect(caiService.send(CHAT, CHARACTER, 'halo')).resolves.toEqual({ ok: false, code, message });
    }
  });

  it('starts a chat with the character name and greeting', async () => {
    const socket = realtime();
    socket.createChat.mockResolvedValue({ chatId: CHAT, greeting: 'Yo' });
    const rest = http();
    rest.characterName.mockResolvedValue('Satoru Gojo');
    const caiService = new CaiService(rest, socket);
    await expect(caiService.startChat(CHARACTER)).resolves.toEqual({ ok: true, value: { chatId: CHAT, characterName: 'Satoru Gojo', greeting: 'Yo' } });
  });

  it('turns unexpected errors into unavailable', async () => {
    const socket = realtime();
    socket.sendMessage.mockRejectedValue(new Error('boom'));
    await expect(new CaiService(http(), socket).send(CHAT, CHARACTER, 'halo'))
      .resolves.toMatchObject({ ok: false, code: 'unavailable' });
  });
});

describe('application wiring', () => {
  let app: Express;
  const previous = { keys: process.env.API_KEYS, token: process.env.CAI_TOKEN };
  const API_KEY = 'k'.repeat(40);

  beforeAll(() => {
    process.env.API_KEYS = API_KEY;
    delete process.env.CAI_TOKEN;
    jest.isolateModules(() => {
      // eslint-disable-next-line @typescript-eslint/no-require-imports
      app = require('../app').default;
    });
  });

  afterAll(() => {
    if (previous.keys === undefined) delete process.env.API_KEYS;
    else process.env.API_KEYS = previous.keys;
    if (previous.token !== undefined) process.env.CAI_TOKEN = previous.token;
  });

  it('mounts /api/cai with its own limiter and behind the API key', async () => {
    expect((await supertest(app).get('/api/cai/characters?q=gojo')).status).toBe(401);
    const response = await supertest(app).get('/api/cai/characters?q=gojo').set('X-API-Key', API_KEY);
    expect(response.status).toBe(503);
    expect(response.headers['ratelimit-limit']).toBe('240');
  });
});
