import { ConcurrencyLimiter } from '../utils/concurrencyLimiter';

const deferred = () => {
  let resolve!: () => void;
  let reject!: (error: Error) => void;
  const promise = new Promise<void>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
};
const tick = () => new Promise((resolve) => setImmediate(resolve));

afterEach(() => jest.useRealTimers());

it('runs at most `concurrency` tasks and starts waiters in order', async () => {
  const limiter = new ConcurrencyLimiter({ concurrency: 2, maxQueued: 5, maxWaitMs: 60_000 });
  const gates = [deferred(), deferred(), deferred(), deferred()];
  const started: number[] = [];
  const runs = gates.map((gate, index) => limiter.run(async () => { started.push(index); await gate.promise; }));
  await tick();
  expect(started).toEqual([0, 1]);
  expect(limiter.stats).toEqual({ active: 2, queued: 2 });
  gates[1].resolve();
  await tick();
  expect(started).toEqual([0, 1, 2]);
  gates[0].resolve(); gates[2].resolve(); gates[3].resolve();
  await Promise.all(runs);
  expect(started).toEqual([0, 1, 2, 3]);
  expect(limiter.stats).toEqual({ active: 0, queued: 0 });
});

it('rejects with 503 when the wait queue is full', async () => {
  const limiter = new ConcurrencyLimiter({ concurrency: 1, maxQueued: 1, maxWaitMs: 60_000 });
  const gate = deferred();
  const first = limiter.run(() => gate.promise);
  const second = limiter.run(async () => undefined);
  const task = jest.fn();
  await expect(limiter.run(task)).rejects.toMatchObject({ statusCode: 503 });
  expect(task).not.toHaveBeenCalled();
  gate.resolve();
  await Promise.all([first, second]);
});

it('gives up waiting after maxWaitMs without running the task', async () => {
  jest.useFakeTimers();
  const limiter = new ConcurrencyLimiter({ concurrency: 1, maxQueued: 4, maxWaitMs: 1000 });
  const gate = deferred();
  const first = limiter.run(() => gate.promise);
  const task = jest.fn();
  const waiting = limiter.run(task);
  const expectation = expect(waiting).rejects.toMatchObject({ statusCode: 503 });
  jest.advanceTimersByTime(1000);
  await expectation;
  expect(task).not.toHaveBeenCalled();
  expect(limiter.stats).toEqual({ active: 1, queued: 0 });
  gate.resolve();
  await first;
  expect(limiter.stats).toEqual({ active: 0, queued: 0 });
});

it('lets one caller wait less than the others', async () => {
  jest.useFakeTimers();
  const limiter = new ConcurrencyLimiter({ concurrency: 1, maxQueued: 4, maxWaitMs: 60_000 });
  const gate = deferred();
  const first = limiter.run(() => gate.promise);
  const patient = limiter.run(async () => 'patient');
  const hurried = expect(limiter.run(async () => 'hurried', 1000)).rejects.toMatchObject({ statusCode: 503 });
  jest.advanceTimersByTime(1000);
  await hurried;
  expect(limiter.stats).toEqual({ active: 1, queued: 1 });
  gate.resolve();
  await first;
  await expect(patient).resolves.toBe('patient');
});

it('frees the slot when a task fails', async () => {
  const limiter = new ConcurrencyLimiter({ concurrency: 1, maxQueued: 1, maxWaitMs: 60_000 });
  await expect(limiter.run(async () => { throw new Error('boom'); })).rejects.toThrow('boom');
  await expect(limiter.run(async () => 'ok')).resolves.toBe('ok');
  expect(limiter.stats).toEqual({ active: 0, queued: 0 });
});
