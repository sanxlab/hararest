import { AppError } from './AppError';

interface Waiter {
  start: () => void;
  timer: NodeJS.Timeout;
}

/**
 * Bounds how many tasks run at once, with a short FIFO queue. A waiter that
 * cannot start within maxWaitMs, or arrives at a full queue, gets a 503 so it
 * does not outlive its caller's own timeout.
 */
export class ConcurrencyLimiter {
  private active = 0;
  private waiters: Waiter[] = [];

  constructor(
    private readonly options: { concurrency: number; maxQueued: number; maxWaitMs: number },
    private readonly busyMessage = 'Server sedang memproses banyak permintaan. Coba lagi sebentar lagi.',
  ) {}

  get stats() {
    return { active: this.active, queued: this.waiters.length };
  }

  /** A caller on a tighter deadline can pass its own maxWaitMs. */
  async run<T>(task: () => Promise<T>, maxWaitMs = this.options.maxWaitMs): Promise<T> {
    await this.acquire(maxWaitMs);
    try {
      return await task();
    } finally {
      this.release();
    }
  }

  private acquire(maxWaitMs: number): Promise<void> {
    if (this.active < this.options.concurrency) {
      this.active++;
      return Promise.resolve();
    }
    if (this.waiters.length >= this.options.maxQueued) {
      return Promise.reject(new AppError(this.busyMessage, 503));
    }
    return new Promise((resolve, reject) => {
      const waiter: Waiter = {
        start: () => {
          clearTimeout(waiter.timer);
          resolve();
        },
        timer: setTimeout(() => {
          this.waiters.splice(this.waiters.indexOf(waiter), 1);
          reject(new AppError(this.busyMessage, 503));
        }, maxWaitMs),
      };
      waiter.timer.unref();
      this.waiters.push(waiter);
    });
  }

  private release() {
    // Hand the slot straight to the next waiter; active stays the same.
    const next = this.waiters.shift();
    if (next) next.start();
    else this.active--;
  }
}
