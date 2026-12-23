import type { IncomingHttpHeaders } from 'node:http';
import type { RequestHandler } from 'express';
import { isCloudflareIp } from '../utils/clientIp';
import { AppError } from '../utils/AppError';
import logger from '../utils/logger';
import { secretMatcher } from '../utils/secrets';

/** Added to every request by a Transform Rule in our own Cloudflare zone. */
const ORIGIN_SECRET_HEADER = 'x-origin-secret';

/**
 * Decides whether a request arrived through our Cloudflare zone. The peer is
 * the address that connected to the Heroku router: a Cloudflare edge for
 * proxied traffic, or the real client for a direct hit.
 *
 * Any Cloudflare customer can point a zone or Worker at the origin, so an edge
 * address alone does not prove the zone is ours; the secret does. Without
 * configured secrets only the address is checked.
 */
export function createOriginCheck(enabled: boolean, secrets: readonly string[] = []) {
  const matches = secretMatcher(secrets);
  return (peer: string | undefined, headers: IncomingHttpHeaders): boolean => {
    if (!enabled) return true;
    if (!isCloudflareIp(peer)) return false;
    if (!secrets.length || matches(headers[ORIGIN_SECRET_HEADER])) return true;
    // Every request landing here means the Transform Rule is missing or stale.
    logger.warn('Cloudflare request without a valid origin secret');
    return false;
  };
}

/**
 * Turns away requests that skip our Cloudflare zone. The bot and the player use
 * the public domain, so only out-of-band access to the origin is refused.
 *
 * /health stays reachable from anywhere, so a platform or uptime probe never
 * breaks; it exposes nothing beyond liveness. Disabled (REQUIRE_CLOUDFLARE
 * unset) the guard is a no-op, which keeps local and container runs working;
 * unsetting the variable also lifts the lock without a redeploy.
 */
export function cloudflareOnly(enabled: boolean, secrets: readonly string[] = []): RequestHandler {
  const allowed = createOriginCheck(enabled, secrets);
  return (req, _res, next) => {
    if (req.path === '/health' || allowed(req.ip, req.headers)) return next();
    next(new AppError('Gunakan domain publik; origin tidak menerima akses langsung.', 403));
  };
}
