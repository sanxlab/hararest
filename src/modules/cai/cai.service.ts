import { AppError } from '../../utils/AppError';
import logger from '../../utils/logger';
import { CaiHttp } from './cai.http';
import { CaiRealtime } from './cai.realtime';
import { CaiCharacter, CaiChatStarted, CaiError, CaiFailureCode, CaiOutcome } from './cai.types';

// Fixed, user-facing text per failure. Upstream detail only reaches the log.
export const CAI_MESSAGES: Record<CaiFailureCode, string> = {
  chat_not_found: 'Obrolan tidak ditemukan di c.ai.',
  rate_limited: 'Karakter sedang sibuk melayani banyak orang. Coba lagi sebentar lagi.',
  timeout: 'Karakter tidak membalas tepat waktu. Coba kirim lagi.',
  filtered: 'Pesan ini ditolak filter c.ai. Coba kalimat lain.',
  account: 'Akun c.ai bot sedang bermasalah. Hubungi owner.',
  unavailable: 'c.ai sedang tidak tersedia. Coba lagi nanti.',
};

const SEARCH_STATUS: Record<CaiFailureCode, number> = {
  chat_not_found: 503, rate_limited: 429, timeout: 504, filtered: 503, account: 503, unavailable: 503,
};

export class CaiService {
  constructor(
    private readonly http: Pick<CaiHttp, 'search' | 'characterName' | 'account'>,
    private readonly realtime: Pick<CaiRealtime, 'createChat' | 'sendMessage' | 'close'>,
  ) {}

  async search(q: string, limit: number): Promise<CaiCharacter[]> {
    try {
      return await this.http.search(q, limit);
    } catch (error) {
      const failure = toFailure(error);
      throw new AppError(CAI_MESSAGES[failure.code], SEARCH_STATUS[failure.code]);
    }
  }

  async startChat(characterId: string, signal?: AbortSignal): Promise<CaiOutcome<CaiChatStarted>> {
    try {
      const characterName = await this.http.characterName(characterId);
      const { chatId, greeting } = await this.realtime.createChat(characterId, signal);
      return { ok: true, value: { chatId, characterName, greeting } };
    } catch (error) {
      return failed(error);
    }
  }

  async send(chatId: string, characterId: string, text: string, signal?: AbortSignal): Promise<CaiOutcome<{ reply: string }>> {
    try {
      return { ok: true, value: { reply: await this.realtime.sendMessage(chatId, characterId, text, signal) } };
    } catch (error) {
      return failed(error);
    }
  }

  close() {
    this.realtime.close();
  }
}

export function createCaiService(token: string): CaiService {
  const http = new CaiHttp({ token });
  return new CaiService(http, new CaiRealtime({ token, account: () => http.account() }));
}

function toFailure(error: unknown): CaiError {
  const failure = error instanceof CaiError
    ? error
    : new CaiError('unavailable', error instanceof Error ? error.message : String(error));
  logger.warn('c.ai request failed', { code: failure.code, detail: failure.message.slice(0, 500) });
  return failure;
}

function failed(error: unknown): { ok: false; code: CaiFailureCode; message: string } {
  const failure = toFailure(error);
  return { ok: false, code: failure.code, message: CAI_MESSAGES[failure.code] };
}
