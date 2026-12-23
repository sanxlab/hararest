import type { RequestHandler } from 'express';
import { isCloudflareIp } from '../utils/clientIp';
import { AppError } from '../utils/AppError';

/**
 * Forces every request to arrive through Cloudflare (the public domain) instead
 * of the herokuapp.com origin directly. With one trusted hop, req.ip is the
 * address that connected to the Heroku router: a Cloudflare edge for proxied
 * traffic, or the real client for a direct hit. The bot and the player both use
 * the public domain, so only out-of-band access to the origin is turned away.
 *
 * /health stays reachable from anywhere, so a platform or uptime probe never
 * breaks; it exposes nothing beyond liveness. Disabled (REQUIRE_CLOUDFLARE
 * unset) the guard is a no-op, which keeps local and container runs working;
 * unsetting the variable also lifts the lock without a redeploy.
 */
export function cloudflareOnly(enabled: boolean): RequestHandler {
  return (req, _res, next) => {
    if (!enabled || req.path === '/health' || isCloudflareIp(req.ip)) return next();
    next(new AppError('Gunakan domain publik; origin tidak menerima akses langsung.', 403));
  };
}
