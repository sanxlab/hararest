import rateLimit from 'express-rate-limit';
import { clientRateLimitKey } from '../utils/clientIp';

// Keyed by the real client behind Cloudflare/Heroku, not the nearest proxy.

// Polling must not consume the quota for starting expensive downloads. This
// permits 16 active jobs at the advertised three-second interval per client IP.
export const jobStatusLimiter = rateLimit({
  windowMs: 60 * 1000, max: 360, standardHeaders: true, legacyHeaders: false, keyGenerator: clientRateLimitKey,
  message: { status: 'fail', message: 'Terlalu sering mengecek status job. Coba lagi nanti.' },
});

// Character.AI chat requests from the bot share one client address, so they get
// their own budget instead of the 60/min shared by every other /api route.
export const caiLimiter = rateLimit({
  windowMs: 60 * 1000, max: 240, standardHeaders: true, legacyHeaders: false, keyGenerator: clientRateLimitKey,
  message: { status: 'fail', message: 'Terlalu banyak permintaan c.ai. Coba lagi sebentar lagi.' },
});

/**
 * General API rate limiter.
 * Allows 60 requests per minute per IP for lightweight endpoints
 * (metadata lookups, health checks, etc.).
 */
export const apiLimiter = rateLimit({
  windowMs: 60 * 1000,
  max: 60,
  keyGenerator: clientRateLimitKey,
  standardHeaders: true,
  legacyHeaders: false,
  message: {
    status: 'fail',
    message: 'Too many requests, please try again later.',
  },
});

/**
 * Strict rate limiter for heavy download/scraping operations.
 * Allows 10 requests per minute per IP to protect against abuse,
 * prevent IP bans from upstream platforms, and limit resource usage.
 */
export const downloadLimiter = rateLimit({
  windowMs: 60 * 1000,
  max: 10,
  keyGenerator: clientRateLimitKey,
  standardHeaders: true,
  legacyHeaders: false,
  message: {
    status: 'fail',
    message: 'Download rate limit exceeded. Please wait before trying again.',
  },
});
