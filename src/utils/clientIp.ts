import type { Request } from 'express';
import { ipKeyGenerator } from 'express-rate-limit';
import { BlockList, isIP } from 'node:net';

// Published at https://www.cloudflare.com/ips/ (checked 2026-12-08).
const CLOUDFLARE_IPV4 = [
  '173.245.48.0/20', '103.21.244.0/22', '103.22.200.0/22', '103.31.4.0/22',
  '141.101.64.0/18', '108.162.192.0/18', '190.93.240.0/20', '188.114.96.0/20',
  '197.234.240.0/22', '198.41.128.0/17', '162.158.0.0/15', '104.16.0.0/13',
  '104.24.0.0/14', '172.64.0.0/13', '131.0.72.0/22',
];
const CLOUDFLARE_IPV6 = [
  '2400:cb00::/32', '2606:4700::/32', '2803:f800::/32', '2405:b500::/32',
  '2405:8100::/32', '2a06:98c0::/29', '2c0f:f248::/32',
];

const cloudflare = new BlockList();
for (const range of CLOUDFLARE_IPV4) {
  const [network, prefix] = range.split('/');
  cloudflare.addSubnet(network, Number(prefix), 'ipv4');
}
for (const range of CLOUDFLARE_IPV6) {
  const [network, prefix] = range.split('/');
  cloudflare.addSubnet(network, Number(prefix), 'ipv6');
}

export function isCloudflareIp(ip: string | undefined): boolean {
  if (!ip) return false;
  const mapped = /^::ffff:(\d+\.\d+\.\d+\.\d+)$/i.exec(ip)?.[1];
  const address = mapped ?? ip;
  const family = isIP(address);
  return family !== 0 && cloudflare.check(address, family === 4 ? 'ipv4' : 'ipv6');
}

/**
 * The client address for rate limiting. req.ip is the nearest trusted hop
 * (TRUST_PROXY_HOPS); only when that hop is a Cloudflare edge is the
 * CF-Connecting-IP header believed. A direct request to the Heroku domain
 * cannot pick its key, because the router appends its real address.
 */
export function clientIp(req: Request): string {
  const peer = req.ip ?? req.socket.remoteAddress ?? '';
  if (!isCloudflareIp(peer)) return peer;
  const forwarded = req.get('cf-connecting-ip')?.trim();
  return forwarded && isIP(forwarded) ? forwarded : peer;
}

// IPv6 clients are grouped by /56 like the library's default key.
export const clientRateLimitKey = (req: Request): string => ipKeyGenerator(clientIp(req));
