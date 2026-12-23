import type { RequestHandler } from 'express';
import { AppError } from '../utils/AppError';
import { parseSecrets, secretMatcher } from '../utils/secrets';

/** API_KEYS: comma-separated; more than one key allows rotation without downtime. */
export const parseApiKeys = (value: string | undefined): string[] => parseSecrets('API_KEYS', value);

/**
 * Requires X-API-Key on every request it guards. With no key configured the
 * check is off, so the bot can start sending the key before it is enforced.
 */
export function createApiKeyAuth(keys: readonly string[]): RequestHandler {
  const matches = secretMatcher(keys);
  return (req, _res, next) => {
    if (!keys.length || matches(req.get('x-api-key'))) return next();
    next(new AppError('API key tidak valid atau tidak ada.', 401));
  };
}
