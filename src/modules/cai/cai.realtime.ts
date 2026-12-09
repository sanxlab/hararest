import { randomUUID } from 'node:crypto';
import { IncomingMessage } from 'node:http';
import { WebSocket } from 'ws';
import { CaiAccount, CaiError } from './cai.types';

// Character.AI's realtime socket (Centrifuge v2), as verified in Scrape/lib/ws.mjs.
// One socket serves every chat: all chat events arrive on the account channel
// user#<id>, so each waiter only accepts events for its own chat or request.
const WS_URL = 'wss://neo.character.ai/connection/websocket';
const USER_AGENT = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36';

type Outbound = Record<string, unknown>;

// Only the fields this client reads; everything else in c.ai events is ignored.
interface Candidate { candidate_id?: unknown; raw_content?: unknown; is_final?: unknown }
interface Event {
  command?: unknown;
  request_id?: unknown;
  chat_id?: unknown;
  comment?: unknown;
  message?: unknown;
  error?: { message?: unknown };
  chat?: { chat_id?: unknown };
  turn?: {
    turn_key?: { chat_id?: unknown };
    author?: { is_human?: unknown };
    primary_candidate_id?: unknown;
    candidates?: unknown;
  };
}
interface Frame {
  id?: unknown;
  ping?: unknown;
  error?: { message?: unknown; code?: unknown };
  push?: { pub?: { data?: unknown } };
}

interface Connection {
  socket: WebSocket;
  pending: Map<number, { resolve: (frame: Frame) => void; reject: (error: CaiError) => void }>;
  seq: number;
  /** When the last frame of any kind (pings included) arrived. */
  lastSeen: number;
  watchdog?: NodeJS.Timeout;
}

interface Waiter {
  chatId: string;
  requestId: string;
  event(event: Event): void;
  fail(error: CaiError): void;
}

// event returns a value to finish the wait; timeout returns the best result or throws.
interface Collector<T> {
  event(event: Event, waiter: Waiter): T | undefined;
  timeout(): T;
}

export interface CaiRealtimeOptions {
  token: string;
  account: () => Promise<CaiAccount>;
  url?: string;
  replyTimeoutMs?: number;
  requestTimeoutMs?: number;
  /**
   * A socket that receives nothing (not even the server's ~25 s pings) for this
   * long is treated as dead: a half-open TCP link never reports a close.
   */
  idleTimeoutMs?: number;
}

export class CaiRealtime {
  private connection?: Promise<Connection>;
  private current?: Connection;
  private waiters = new Set<Waiter>();
  private closed = false;
  private readonly url: string;
  private readonly replyTimeoutMs: number;
  private readonly requestTimeoutMs: number;
  private readonly idleTimeoutMs: number;

  constructor(private readonly options: CaiRealtimeOptions) {
    this.url = options.url ?? WS_URL;
    this.replyTimeoutMs = options.replyTimeoutMs ?? 90_000;
    this.requestTimeoutMs = options.requestTimeoutMs ?? 15_000;
    this.idleTimeoutMs = options.idleTimeoutMs ?? 60_000;
  }

  createChat(characterId: string, signal?: AbortSignal): Promise<{ chatId: string; greeting: string }> {
    let chatId: string = randomUUID();
    let created = false;
    let greeting = '';
    return this.converse(chatId, (requestId, account) => ({
      command: 'create_chat',
      request_id: requestId,
      payload: {
        chat_type: 'TYPE_ONE_ON_ONE',
        chat: {
          chat_id: chatId, creator_id: account.id, visibility: 'VISIBILITY_PRIVATE',
          character_id: characterId, type: 'TYPE_ONE_ON_ONE',
        },
        with_greeting: true,
      },
    }), {
      event: (event, waiter) => {
        if (event.command === 'create_chat_response') {
          created = true;
          // The server may assign its own id; later turns carry that one.
          if (typeof event.chat?.chat_id === 'string') chatId = waiter.chatId = event.chat.chat_id;
          return undefined;
        }
        const reply = characterTurn(event);
        if (!reply) return undefined;
        greeting = reply.text;
        return reply.final ? { chatId, greeting: greeting.trim() } : undefined;
      },
      timeout: () => {
        if (!created) throw new CaiError('timeout', 'create_chat timed out');
        return { chatId, greeting: greeting.trim() };
      },
    }, signal);
  }

  sendMessage(chatId: string, characterId: string, text: string, signal?: AbortSignal): Promise<string> {
    let latest = '';
    return this.converse(chatId, (requestId, account) => {
      const candidateId = randomUUID();
      return {
        command: 'create_and_generate_turn',
        request_id: requestId,
        payload: {
          chat_type: 'TYPE_ONE_ON_ONE', num_candidates: 1, tts_enabled: false, selected_language: '',
          character_id: characterId, user_name: account.name,
          turn: {
            turn_key: { turn_id: randomUUID(), chat_id: chatId },
            author: { author_id: account.id, is_human: true, name: account.name },
            candidates: [{ candidate_id: candidateId, raw_content: text }],
            primary_candidate_id: candidateId,
          },
        },
      };
    }, {
      event: event => {
        const reply = characterTurn(event);
        if (!reply) return undefined;
        latest = reply.text;
        if (!reply.final) return undefined;
        if (!latest.trim()) throw new CaiError('unavailable', 'empty final reply');
        return latest.trim();
      },
      timeout: () => {
        if (latest.trim()) return latest.trim();
        throw new CaiError('timeout', 'no reply text before timeout');
      },
    }, signal);
  }

  close() {
    this.closed = true;
    const connection = this.current;
    this.current = undefined;
    this.connection = undefined;
    connection?.socket.terminate();
    this.failAll(new CaiError('unavailable', 'client closed'));
  }

  private async converse<T>(
    chatId: string,
    data: (requestId: string, account: CaiAccount) => Outbound,
    collector: Collector<T>,
    signal?: AbortSignal,
  ): Promise<T> {
    if (this.closed) throw new CaiError('unavailable', 'client closed');
    if (signal?.aborted) throw new CaiError('unavailable', 'aborted');
    const connection = await this.connect();
    const account = await this.options.account();
    const requestId = randomUUID();
    return new Promise<T>((resolve, reject) => {
      let finished = false;
      const finish = (settle: () => void) => {
        if (finished) return;
        finished = true;
        clearTimeout(timer);
        this.waiters.delete(waiter);
        signal?.removeEventListener('abort', onAbort);
        settle();
      };
      const waiter: Waiter = {
        chatId,
        requestId,
        event: event => {
          try {
            const failure = eventFailure(event);
            if (failure) {
              finish(() => reject(failure));
              return;
            }
            const value = collector.event(event, waiter);
            if (value !== undefined) finish(() => resolve(value));
          } catch (error) {
            finish(() => reject(toCaiError(error)));
          }
        },
        fail: error => finish(() => reject(error)),
      };
      const timer = setTimeout(() => {
        try {
          const value = collector.timeout();
          finish(() => resolve(value));
        } catch (error) {
          finish(() => reject(toCaiError(error)));
        }
      }, this.replyTimeoutMs);
      const onAbort = () => finish(() => reject(new CaiError('unavailable', 'aborted')));
      signal?.addEventListener('abort', onAbort, { once: true });
      this.waiters.add(waiter);
      this.request(connection, { rpc: { method: 'unused_command', data: data(requestId, account) } })
        .catch(error => waiter.fail(toCaiError(error)));
    });
  }

  private connect(): Promise<Connection> {
    if (!this.connection) {
      const attempt = this.open();
      this.connection = attempt;
      attempt.catch(() => {
        if (this.connection === attempt) this.connection = undefined;
      });
    }
    return this.connection;
  }

  private async open(): Promise<Connection> {
    const account = await this.options.account();
    const socket = new WebSocket(this.url, {
      headers: {
        'user-agent': USER_AGENT,
        origin: 'https://character.ai',
        'accept-language': 'en-US,en;q=0.9',
        // Auth is cookie-only; the token must never appear in a frame.
        cookie: `HTTP_AUTHORIZATION="Token ${this.options.token}"`,
      },
      handshakeTimeout: this.requestTimeoutMs,
    });
    const connection: Connection = { socket, pending: new Map(), seq: 0, lastSeen: Date.now() };
    socket.on('error', () => undefined);
    await new Promise<void>((resolve, reject) => {
      socket.once('open', () => resolve());
      socket.once('unexpected-response', (request, response: IncomingMessage) => {
        const status = response.statusCode ?? 0;
        request.destroy();
        reject(new CaiError(status === 401 || status === 403 ? 'account' : 'unavailable', `handshake ${status}`));
      });
      socket.once('error', error => reject(new CaiError('unavailable', `websocket error: ${error.message}`)));
      socket.once('close', code => reject(new CaiError('unavailable', `socket closed before open: ${code}`)));
    });
    socket.on('message', raw => this.receive(connection, raw.toString()));
    socket.on('close', code => this.dropped(connection, code));
    try {
      await this.request(connection, { connect: {} });
      await this.request(connection, { subscribe: { channel: `user#${account.id}` } });
    } catch (error) {
      socket.terminate();
      throw toCaiError(error);
    }
    if (this.closed) {
      socket.terminate();
      throw new CaiError('unavailable', 'client closed');
    }
    this.current = connection;
    connection.watchdog = setInterval(() => {
      if (Date.now() - connection.lastSeen > this.idleTimeoutMs) {
        this.kill(connection, `socket silent for ${this.idleTimeoutMs}ms`);
      }
    }, Math.max(50, Math.floor(this.idleTimeoutMs / 3)));
    connection.watchdog.unref();
    return connection;
  }

  private request(connection: Connection, frame: Outbound): Promise<Frame> {
    const id = ++connection.seq;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        connection.pending.delete(id);
        reject(new CaiError('timeout', `no response to frame ${id}`));
        // A frame the server never answered means the link is gone; keeping it
        // would make every later request time out the same way.
        this.kill(connection, `no response to frame ${id}`);
      }, this.requestTimeoutMs);
      connection.pending.set(id, {
        resolve: value => { clearTimeout(timer); connection.pending.delete(id); resolve(value); },
        reject: error => { clearTimeout(timer); connection.pending.delete(id); reject(error); },
      });
      try {
        connection.socket.send(JSON.stringify({ ...frame, id }));
      } catch (error) {
        connection.pending.get(id)?.reject(toCaiError(error));
      }
    });
  }

  private receive(connection: Connection, text: string) {
    connection.lastSeen = Date.now();
    let frame: Frame;
    try {
      frame = JSON.parse(text) as Frame;
    } catch {
      return;
    }
    if (frame === null || typeof frame !== 'object') return;
    // Keepalive: a bare {} or {"ping":{}} must be answered, or the server closes with 3012.
    if (frame.ping !== undefined || Object.keys(frame).length === 0) {
      try { connection.socket.send('{"pong":{}}'); } catch { /* the close handler reports it */ }
      return;
    }
    if (typeof frame.id === 'number' && connection.pending.has(frame.id)) {
      const pending = connection.pending.get(frame.id)!;
      if (frame.error) pending.reject(rpcFailure(frame.error));
      else pending.resolve(frame);
      return;
    }
    const data = frame.push?.pub?.data;
    if (!data || typeof data !== 'object') return;
    const event = data as Event;
    const chatId = event.chat?.chat_id ?? event.turn?.turn_key?.chat_id ?? event.chat_id;
    const requestId = event.request_id;
    for (const waiter of [...this.waiters]) {
      if ((requestId && waiter.requestId === requestId) || (chatId && waiter.chatId === chatId)) waiter.event(event);
    }
  }

  private dropped(connection: Connection, code: number) {
    this.discard(connection, new CaiError('unavailable', `socket closed (${code})`));
  }

  /** Closes a connection that stopped answering and fails everything waiting on it now. */
  private kill(connection: Connection, reason: string) {
    connection.socket.terminate();
    this.discard(connection, new CaiError('unavailable', reason));
  }

  private discard(connection: Connection, error: CaiError) {
    clearInterval(connection.watchdog);
    for (const pending of [...connection.pending.values()]) pending.reject(error);
    if (this.current !== connection) return;
    this.current = undefined;
    this.connection = undefined;
    this.failAll(error);
  }

  private failAll(error: CaiError) {
    for (const waiter of [...this.waiters]) waiter.fail(error);
  }
}

function characterTurn(event: Event): { text: string; final: boolean } | undefined {
  if (event.command !== 'add_turn' && event.command !== 'update_turn') return undefined;
  const turn = event.turn;
  if (!turn || turn.author?.is_human === true) return undefined;
  const candidates: Candidate[] = Array.isArray(turn.candidates) ? turn.candidates : [];
  const primary = candidates.find(candidate => candidate.candidate_id === turn.primary_candidate_id)
    ?? candidates[candidates.length - 1];
  if (typeof primary?.raw_content !== 'string') return undefined;
  return { text: primary.raw_content, final: primary.is_final === true };
}

function eventFailure(event: Event): CaiError | undefined {
  if (event.command === 'filter_user_input') return new CaiError('filtered', 'filter_user_input');
  if (event.command !== 'neo_error') return undefined;
  const detail = String(event.comment ?? event.error?.message ?? event.message ?? 'neo_error');
  return new CaiError(/not.?found|does not exist/i.test(detail) ? 'chat_not_found' : 'unavailable', `neo_error: ${detail}`);
}

// c.ai answers a rejected rpc (e.g. an unknown chat_id) with the neo_error event
// serialised into error.message, so it gets the same mapping as a pushed one.
function rpcFailure(error: NonNullable<Frame['error']>): CaiError {
  const message = String(error.message ?? error.code);
  try {
    const parsed: unknown = JSON.parse(message);
    if (parsed !== null && typeof parsed === 'object') {
      const failure = eventFailure(parsed as Event);
      if (failure) return failure;
    }
  } catch {
    // Not JSON: a plain protocol error.
  }
  return new CaiError('unavailable', `protocol error: ${message}`);
}

function toCaiError(error: unknown): CaiError {
  if (error instanceof CaiError) return error;
  return new CaiError('unavailable', error instanceof Error ? error.message : String(error));
}
