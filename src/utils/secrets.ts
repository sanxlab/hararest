import { createHash, timingSafeEqual } from 'node:crypto';

/** Reads comma-separated secrets; more than one allows rotation without downtime. */
export function parseSecrets(name: string, value: string | undefined): string[] {
  const secrets = (value ?? '').split(',').map((secret) => secret.trim()).filter(Boolean);
  for (const secret of secrets) {
    if (secret.length < 32 || /\s/.test(secret)) {
      throw new Error(`${name} entries need at least 32 characters without whitespace.`);
    }
  }
  return secrets;
}

const digest = (value: string) => createHash('sha256').update(value).digest();

/** Compares fixed-length digests in constant time. With no secrets nothing matches. */
export function secretMatcher(secrets: readonly string[]): (provided: unknown) => boolean {
  const expected = secrets.map(digest);
  return (provided) => {
    if (typeof provided !== 'string' || !provided) return false;
    const candidate = digest(provided);
    let valid = false;
    for (const secret of expected) valid = timingSafeEqual(candidate, secret) || valid;
    return valid;
  };
}
