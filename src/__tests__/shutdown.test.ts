import { createShutdown } from '../utils/shutdown';

function setup(options: { closeNever?: boolean; flushFails?: boolean } = {}) {
  let closeCallback: (() => void) | undefined;
  const deps = {
    server: { close: jest.fn((callback: () => void) => { closeCallback = callback; }) },
    closePlayer: jest.fn(),
    closeJobs: jest.fn().mockResolvedValue(undefined),
    flushCookies: options.flushFails
      ? jest.fn().mockRejectedValue(new Error('helper down'))
      : jest.fn().mockResolvedValue(undefined),
    stopCookies: jest.fn(),
    exit: jest.fn(),
    log: { info: jest.fn(), error: jest.fn() },
    timeoutMs: 10_000,
  };
  const shutdown = createShutdown(deps);
  const drain = async () => {
    closeCallback?.();
    for (let i = 0; i < 5; i++) await Promise.resolve();
  };
  return { deps, shutdown, drain };
}

beforeEach(() => jest.useFakeTimers());
afterEach(() => jest.useRealTimers());

it('drains, flushes cookies and exits 0 on SIGTERM', async () => {
  const { deps, shutdown, drain } = setup();
  shutdown('SIGTERM', 0);
  expect(deps.closePlayer).toHaveBeenCalled();
  expect(deps.closeJobs).toHaveBeenCalled();
  await drain();
  expect(deps.flushCookies).toHaveBeenCalled();
  expect(deps.stopCookies).toHaveBeenCalled();
  expect(deps.exit).toHaveBeenCalledWith(0);
  jest.advanceTimersByTime(10_000);
  expect(deps.exit).toHaveBeenCalledTimes(1);
});

it('forces exit 1 when an unhandled rejection cannot drain connections in time', () => {
  const { deps, shutdown } = setup();
  shutdown('unhandledRejection', 1);
  // An open download keeps server.close() from ever calling back.
  jest.advanceTimersByTime(9_999);
  expect(deps.exit).not.toHaveBeenCalled();
  jest.advanceTimersByTime(1);
  expect(deps.exit).toHaveBeenCalledWith(1);
  expect(deps.log.error).toHaveBeenCalledWith(expect.stringContaining('in time'));
});

it('keeps the failure exit code after a clean drain', async () => {
  const { deps, shutdown, drain } = setup();
  shutdown('unhandledRejection', 1);
  await drain();
  expect(deps.exit).toHaveBeenCalledWith(1);
});

it('still exits when the cookie flush fails', async () => {
  const { deps, shutdown, drain } = setup({ flushFails: true });
  shutdown('SIGTERM', 0);
  await drain();
  expect(deps.exit).toHaveBeenCalledWith(0);
});

it('ignores a second trigger while shutting down', () => {
  const { deps, shutdown } = setup();
  shutdown('SIGTERM', 0);
  shutdown('unhandledRejection', 1);
  expect(deps.server.close).toHaveBeenCalledTimes(1);
  expect(deps.closeJobs).toHaveBeenCalledTimes(1);
});
