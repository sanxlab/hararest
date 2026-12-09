import { AddressInfo } from 'node:net';
import { IncomingMessage } from 'node:http';
import { WebSocket, WebSocketServer } from 'ws';
import { CaiRealtime } from '../modules/cai/cai.realtime';
import { CaiError } from '../modules/cai/cai.types';

const TOKEN = 'a'.repeat(40);
const account = async () => ({ id: '42', name: 'Hara' });

interface RpcData {
  command: string;
  request_id: string;
  payload: {
    chat?: { chat_id: string; character_id: string };
    turn?: { turn_key: { chat_id: string }; candidates: Array<{ raw_content: string }> };
  };
}
type RpcHandler = (data: RpcData, push: (event: object) => void, socket: WebSocket) => void;

interface FakeServer {
  url: string;
  frames: string[];
  cookies: string[];
  connections: () => number;
  onRpc: (handler: RpcHandler) => void;
  closeClients: () => void;
  /** Keeps current sockets open but stops sending anything on them, like a half-open TCP link. */
  mute: () => void;
  stop: () => Promise<void>;
}

// rpcError: answer the rpc frame itself with this error instead of accepting it, as c.ai does for a missing chat.
async function fakeServer(options: { reject?: number; rpcError?: (data: RpcData) => object | undefined } = {}): Promise<FakeServer> {
  const frames: string[] = [];
  const cookies: string[] = [];
  let connections = 0;
  let handler: RpcHandler = () => undefined;
  const muted = new Set<WebSocket>();
  const server = new WebSocketServer({
    host: '127.0.0.1',
    port: 0,
    verifyClient: (_info, done) => (options.reject ? done(false, options.reject) : done(true)),
  });
  server.on('connection', (socket: WebSocket, request: IncomingMessage) => {
    connections++;
    cookies.push(String(request.headers.cookie ?? ''));
    const push = (event: object) => muted.has(socket) || socket.send(JSON.stringify({ push: { channel: 'user#42', pub: { data: event } } }));
    socket.on('message', raw => {
      if (muted.has(socket)) return;
      const text = raw.toString();
      frames.push(text);
      const frame = JSON.parse(text);
      if (frame.connect) socket.send(JSON.stringify({ id: frame.id, connect: { client: 'test', ping: 25, pong: true } }));
      else if (frame.subscribe) socket.send(JSON.stringify({ id: frame.id, subscribe: {} }));
      else if (frame.rpc && options.rpcError?.(frame.rpc.data)) {
        socket.send(JSON.stringify({ id: frame.id, error: { code: 100, message: JSON.stringify(options.rpcError(frame.rpc.data)) } }));
      } else if (frame.rpc) {
        socket.send(JSON.stringify({ id: frame.id, rpc: { data: { command: 'accepted', request_id: frame.rpc.data.request_id } } }));
        handler(frame.rpc.data, push, socket);
      }
    });
  });
  await new Promise<void>(resolve => server.once('listening', () => resolve()));
  const { port } = server.address() as AddressInfo;
  return {
    url: `ws://127.0.0.1:${port}`,
    frames,
    cookies,
    connections: () => connections,
    onRpc: next => { handler = next; },
    closeClients: () => { for (const client of server.clients) client.close(1011, 'test'); },
    mute: () => { for (const client of server.clients) muted.add(client); },
    stop: () => new Promise(resolve => {
      for (const client of server.clients) client.terminate();
      server.close(() => resolve());
    }),
  };
}

const turn = (chatId: string, text: string, final: boolean, human = false) => ({
  command: 'update_turn',
  turn: {
    turn_key: { chat_id: chatId, turn_id: 't' },
    author: human ? { author_id: '42', is_human: true } : { author_id: 'char' },
    primary_candidate_id: 'c',
    candidates: [{ candidate_id: 'c', raw_content: text, is_final: final }],
  },
});

const chatOf = (data: RpcData) => data.payload.turn?.turn_key.chat_id ?? data.payload.chat?.chat_id ?? '';

let server: FakeServer;
let realtime: CaiRealtime | undefined;

afterEach(async () => {
  realtime?.close();
  realtime = undefined;
  await server?.stop();
});

async function expectCaiError(promise: Promise<unknown>, code: string) {
  const error = await promise.then(() => undefined, (caught: unknown) => caught);
  expect(error).toBeInstanceOf(CaiError);
  expect(error).toMatchObject({ code });
}

it('creates a chat and returns its greeting', async () => {
  server = await fakeServer();
  server.onRpc((data, push) => {
    expect(data.command).toBe('create_chat');
    expect(data.payload.chat?.character_id).toBe('character-1');
    const chatId = chatOf(data);
    push({ command: 'create_chat_response', chat: { chat_id: chatId } });
    push({ ...turn(chatId, 'Ha', false), command: 'add_turn' });
    push(turn(chatId, 'Halo', true));
  });
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  const created = await realtime.createChat('character-1');
  expect(created.greeting).toBe('Halo');
  expect(created.chatId).toMatch(/^[0-9a-f-]{36}$/);
});

it('keeps replies of concurrent chats apart', async () => {
  server = await fakeServer();
  const waiting: Array<() => void> = [];
  server.onRpc((data, push) => {
    expect(data.command).toBe('create_and_generate_turn');
    const chatId = chatOf(data);
    // Echo the human turn, then hold the reply until both chats are waiting.
    push(turn(chatId, data.payload.turn?.candidates[0].raw_content ?? '', true, true));
    waiting.push(() => undefined);
    if (waiting.length === 2) {
      push(turn('chat-b', 'Balasan B', false));
      push(turn('chat-a', 'Balasan', false));
      push(turn('chat-b', 'Balasan B final', true));
      push(turn('chat-a', 'Balasan A final', true));
    }
  });
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  const [a, b] = await Promise.all([
    realtime.sendMessage('chat-a', 'character-1', 'halo A'),
    realtime.sendMessage('chat-b', 'character-2', 'halo B'),
  ]);
  expect(a).toBe('Balasan A final');
  expect(b).toBe('Balasan B final');
  expect(server.connections()).toBe(1);
});

it('answers server pings with pong', async () => {
  server = await fakeServer();
  server.onRpc((data, push, socket) => {
    socket.send('{}');
    setTimeout(() => push(turn(chatOf(data), 'ok', true)), 50);
  });
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await realtime.sendMessage('chat-a', 'character-1', 'halo');
  expect(server.frames).toContain('{"pong":{}}');
});

it('returns partial text when the reply times out', async () => {
  server = await fakeServer();
  server.onRpc((data, push) => push(turn(chatOf(data), 'setengah', false)));
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url, replyTimeoutMs: 200 });
  await expect(realtime.sendMessage('chat-a', 'character-1', 'halo')).resolves.toBe('setengah');
});

it('rejects with timeout when no text arrives', async () => {
  server = await fakeServer();
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url, replyTimeoutMs: 200 });
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'timeout');
});

it('rejects an empty final reply as unavailable', async () => {
  server = await fakeServer();
  server.onRpc((data, push) => push(turn(chatOf(data), '   ', true)));
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'unavailable');
});

it('fails waiters immediately when the socket closes', async () => {
  server = await fakeServer();
  server.onRpc(() => setTimeout(() => server.closeClients(), 20));
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  const started = Date.now();
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'unavailable');
  expect(Date.now() - started).toBeLessThan(1000);

  server.onRpc((data, push) => push(turn(chatOf(data), 'kembali', true)));
  await expect(realtime.sendMessage('chat-a', 'character-1', 'lagi')).resolves.toBe('kembali');
  expect(server.connections()).toBe(2);
});

it('maps neo_error for a missing chat to chat_not_found', async () => {
  server = await fakeServer();
  server.onRpc((data, push) => push({ command: 'neo_error', request_id: data.request_id, comment: 'chat does not exist' }));
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'chat_not_found');
});

it('maps a missing chat reported in the rpc reply to chat_not_found', async () => {
  // Shape observed from c.ai in production for an unknown chat_id.
  server = await fakeServer({ rpcError: data => ({
    command: 'neo_error', request_id: data.request_id,
    comment: `not found: '${chatOf(data)}': no such chat`, error_code: 404, sub_code: null, retry_after_seconds: null,
  }) });
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'chat_not_found');
});

it('maps other rpc reply errors to unavailable', async () => {
  server = await fakeServer({ rpcError: data => ({ command: 'neo_error', request_id: data.request_id, comment: 'internal', error_code: 500 }) });
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'unavailable');
});

it('maps other neo_error events to unavailable', async () => {
  server = await fakeServer();
  server.onRpc((data, push) => push({ command: 'neo_error', request_id: data.request_id, comment: 'internal' }));
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'unavailable');
});

it('maps filter_user_input to filtered', async () => {
  server = await fakeServer();
  server.onRpc((data, push) => push({ command: 'filter_user_input', request_id: data.request_id, chat_id: chatOf(data) }));
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'filtered');
});

it('maps a rejected handshake to account', async () => {
  server = await fakeServer({ reject: 401 });
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await expectCaiError(realtime.sendMessage('chat-a', 'character-1', 'halo'), 'account');
});

it('never sends the token in a frame', async () => {
  server = await fakeServer();
  server.onRpc((data, push) => push(turn(chatOf(data), 'ok', true)));
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url });
  await realtime.sendMessage('chat-a', 'character-1', 'halo');
  expect(server.cookies[0]).toBe(`HTTP_AUTHORIZATION="Token ${TOKEN}"`);
  expect(server.frames.length).toBeGreaterThan(0);
  for (const frame of server.frames) expect(frame).not.toContain(TOKEN);
});

it('reconnects when a frame gets no answer on a silent socket', async () => {
  server = await fakeServer();
  server.onRpc((data, push) => push(turn(chatOf(data), 'Balasan', true)));
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url, requestTimeoutMs: 200 });
  await expect(realtime.sendMessage('chat-1', 'character-1', 'halo')).resolves.toBe('Balasan');
  server.mute();
  await expectCaiError(realtime.sendMessage('chat-1', 'character-1', 'lagi'), 'unavailable');
  await expect(realtime.sendMessage('chat-1', 'character-1', 'sekali lagi')).resolves.toBe('Balasan');
  expect(server.connections()).toBe(2);
});

it('fails waiters soon after the socket goes silent', async () => {
  server = await fakeServer();
  server.onRpc(() => server.mute());
  realtime = new CaiRealtime({ token: TOKEN, account, url: server.url, replyTimeoutMs: 10_000, idleTimeoutMs: 300 });
  const started = Date.now();
  await expectCaiError(realtime.sendMessage('chat-1', 'character-1', 'halo'), 'unavailable');
  expect(Date.now() - started).toBeLessThan(3_000);
});
