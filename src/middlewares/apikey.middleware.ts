import { createHash, timingSafeEqual } from 'node:crypto';
import type { RequestHandler } from 'express';
import { AppError } from '../utils/AppError';

/** API_KEYS: comma-separated; more than one key allows rotation without downtime. */
export function parseApiKeys(value: string | undefined): string[] {
  const keys = (value ?? '').split(',').map((key) => key.trim()).filter(Boolean);
  for (const key of keys) {
    if (key.length < 32 || /\s/.test(key)) {
      throw new Error('API_KEYS entries need at least 32 characters without whitespace.');
    }
  }
  return keys;
}

const digest = (value: string) => createHash('sha256').update(value).digest();

/**
 * Requires X-API-Key on every request it guards. With no key configured the
 * check is off, so the bot can start sending the key before it is enforced.
 * Keys are compared as fixed-length digests in constant time.
 */
export function createApiKeyAuth(keys: readonly string[]): RequestHandler {
  const expected = keys.map(digest);
  return (req, _res, next) => {
    if (!expected.length) return next();
    const provided = req.get('x-api-key');
    const candidate = digest(provided ?? '');
    let valid = false;
    for (const key of expected) valid = timingSafeEqual(candidate, key) || valid;
    if (!provided || !valid) return next(new AppError('API key tidak valid atau tidak ada.', 401));
    next();
  };
}
