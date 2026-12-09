import { createHash } from 'node:crypto';
import { NextFunction, Request, Response, Router } from 'express';
import { config } from '../../config/default';
import { AppError } from '../../utils/AppError';
import { JobService } from '../jobs/jobs.service';
import { jobService } from '../jobs/jobs.route';
import { CaiService, createCaiService } from './cai.service';

const CHARACTER_ID = /^[A-Za-z0-9_-]{8,64}$/;
const CHAT_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const MAX_TEXT = 2000;
const MAX_QUERY = 100;

type Service = Pick<CaiService, 'search' | 'startChat' | 'send'>;

function field(body: unknown, name: string): unknown {
  return body && typeof body === 'object' ? (body as Record<string, unknown>)[name] : undefined;
}

function characterId(body: unknown): string {
  const value = field(body, 'characterId');
  if (typeof value !== 'string' || !CHARACTER_ID.test(value)) throw new AppError('characterId tidak valid.', 400);
  return value;
}

export function createCaiRouter(service: Service | null, jobs: JobService): Router {
  const router = Router();

  router.use((_req: Request, _res: Response, next: NextFunction) => {
    next(service ? undefined : new AppError('Fitur c.ai belum dikonfigurasi.', 503));
  });
  if (!service) return router;

  const accept = (req: Request, res: Response, endpoint: string, input: object, key: string | undefined, work: (signal: AbortSignal) => Promise<unknown>) => {
    const fingerprint = createHash('sha256')
      .update('cai').update('\0').update(endpoint).update('\0').update(JSON.stringify(input)).update('\0').update(key ?? '')
      .digest('hex');
    const job = jobs.submit(fingerprint, async signal => ({ kind: 'data' as const, data: await work(signal) }), key, 'cai');
    res.set('Cache-Control', 'no-store')
      .set('Location', `/api/jobs/${job.id}`)
      .set('Retry-After', String(Math.ceil(job.pollAfterMs / 1000)))
      .status(202)
      .json({ status: 'success', data: job });
  };

  router.get('/characters', async (req: Request, res: Response, next: NextFunction) => {
    try {
      const q = typeof req.query.q === 'string' ? req.query.q.trim() : '';
      if (q.length > MAX_QUERY) throw new AppError(`q maksimal ${MAX_QUERY} karakter.`, 400);
      const limit = req.query.limit === undefined ? 10 : Number(req.query.limit);
      if (!Number.isInteger(limit) || limit < 1 || limit > 10) throw new AppError('limit harus 1 sampai 10.', 400);
      const characters = await service.search(q, limit);
      res.set('Cache-Control', 'no-store').json({ status: 'success', data: { characters } });
    } catch (error) {
      next(error);
    }
  });

  router.post('/chats', (req: Request, res: Response, next: NextFunction) => {
    try {
      const id = characterId(req.body);
      accept(req, res, 'chats', { characterId: id }, req.get('Idempotency-Key'), signal => service.startChat(id, signal));
    } catch (error) {
      next(error);
    }
  });

  router.post('/chats/:chatId/messages', (req: Request, res: Response, next: NextFunction) => {
    try {
      const key = req.get('Idempotency-Key');
      if (!key) throw new AppError('Idempotency-Key wajib diisi.', 400);
      const chatId = String(req.params.chatId);
      if (!CHAT_ID.test(chatId)) throw new AppError('chatId tidak valid.', 400);
      const id = characterId(req.body);
      const raw = field(req.body, 'text');
      const text = typeof raw === 'string' ? raw.trim() : '';
      if (!text || text.length > MAX_TEXT) throw new AppError(`text harus 1 sampai ${MAX_TEXT} karakter.`, 400);
      accept(req, res, 'messages', { chatId, characterId: id, text }, key, signal => service.send(chatId, id, text, signal));
    } catch (error) {
      next(error);
    }
  });

  return router;
}

export const caiService = config.caiToken ? createCaiService(config.caiToken) : null;
export default createCaiRouter(caiService, jobService);
