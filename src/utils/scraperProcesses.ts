import { config } from '../config/default';
import { ConcurrencyLimiter } from './concurrencyLimiter';

// Python scrapers and yt-dlp metadata calls (AVScan, Facebook, Instagram, TikTok)
// each cost a process and tens of MB. YouTube downloads keep their own limit.
// A queued request waits at most 60 s, well inside the bot's request budget.
export const scraperProcesses = new ConcurrencyLimiter({
  concurrency: config.scraperConcurrency,
  maxQueued: 8,
  maxWaitMs: 60_000,
});
