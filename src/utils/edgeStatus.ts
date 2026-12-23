/**
 * Cloudflare replaces the body of every 502 and 504 from the origin with its own
 * error page, so the client would never see our message. It passes 503 through.
 * Errors keep 502/504 internally; only the status sent to the client changes.
 */
export function edgeStatus(statusCode: number): number {
  return statusCode === 502 || statusCode === 504 ? 503 : statusCode;
}
