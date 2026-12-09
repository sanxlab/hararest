export type CaiFailureCode = 'chat_not_found' | 'rate_limited' | 'timeout' | 'filtered' | 'account' | 'unavailable';

// detail goes to logs only; callers show the fixed message for code instead.
export class CaiError extends Error {
  constructor(public code: CaiFailureCode, detail: string) {
    super(detail);
    this.name = 'CaiError';
  }
}

export interface CaiCharacter { id: string; name: string; title: string; author: string; interactions: number }
export interface CaiAccount { id: string; name: string }
export interface CaiChatStarted { chatId: string; characterName: string; greeting: string }
export type CaiOutcome<T> = { ok: true; value: T } | { ok: false; code: CaiFailureCode; message: string };
