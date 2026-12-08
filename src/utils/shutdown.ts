interface ShutdownDeps {
  server: { close: (callback: () => void) => unknown };
  closePlayer: () => void;
  closeJobs: () => Promise<void>;
  flushCookies: () => Promise<void>;
  stopCookies: () => void;
  exit: (code: number) => void;
  log: { info: (message: string) => void; error: (message: string, meta?: object) => void };
  timeoutMs?: number;
}

/**
 * One shutdown path for signals and crashes: stop accepting connections,
 * wait for in-flight requests, flush the cookie jar, then exit with the
 * caller's code. If draining hangs (e.g. a long download), exit 1 after
 * timeoutMs so the platform restarts a process that no longer serves.
 */
export function createShutdown(deps: ShutdownDeps) {
  let started = false;
  return (reason: string, exitCode: number) => {
    if (started) return;
    started = true;
    deps.log.info(`${reason}: shutting down gracefully...`);
    const force = setTimeout(() => {
      deps.log.error('Could not close connections in time. Forcefully shutting down.');
      deps.exit(1);
    }, deps.timeoutMs ?? 10_000);

    deps.closePlayer();
    const jobsClosed = deps.closeJobs();
    deps.server.close(async () => {
      try {
        await jobsClosed;
        await deps.flushCookies();
        deps.stopCookies();
        deps.log.info('All connections closed. Exiting.');
      } catch (error) {
        deps.log.error('Shutdown cleanup failed', { error: error instanceof Error ? error.message : String(error) });
      } finally {
        clearTimeout(force);
        deps.exit(exitCode);
      }
    });
  };
}
