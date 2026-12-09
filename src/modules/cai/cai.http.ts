import { CaiAccount, CaiCharacter, CaiError } from './cai.types';

// REST side of Character.AI (neo.character.ai), as verified in Scrape/lib/http.mjs.
const BASE = 'https://neo.character.ai';
// The site's home feed; search with no query returns nothing, so this is the trending list.
const FEED_BASE = 'https://feed.api.character.ai';
const USER_AGENT = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36';
const REQUEST_TIMEOUT_MS = 15_000;

interface Fields { [key: string]: unknown }

export interface CaiHttpOptions {
  token: string;
  fetchImpl?: typeof fetch;
  base?: string;
  feedBase?: string;
}

export class CaiHttp {
  private readonly fetchImpl: typeof fetch;
  private readonly base: string;
  private readonly feedBase: string;
  private cachedAccount?: Promise<CaiAccount>;

  constructor(private readonly options: CaiHttpOptions) {
    this.fetchImpl = options.fetchImpl ?? fetch;
    this.base = options.base ?? BASE;
    this.feedBase = options.feedBase ?? FEED_BASE;
  }

  account(): Promise<CaiAccount> {
    if (!this.cachedAccount) {
      const attempt = this.get('/user/').then(body => {
        const user = asFields(asFields(body.user).user);
        const outer = asFields(body.user);
        const id = String(user.id ?? outer.id ?? outer.user_id ?? '');
        if (!id) throw new CaiError('account', 'account id missing from /user/');
        return { id, name: text(user.name) || text(user.username) || 'user' };
      });
      this.cachedAccount = attempt;
      attempt.catch(() => {
        if (this.cachedAccount === attempt) this.cachedAccount = undefined;
      });
    }
    return this.cachedAccount;
  }

  async search(query: string, limit: number): Promise<CaiCharacter[]> {
    let characters: unknown[];
    if (query) {
      const body = await this.get(`/search/v1/character?${new URLSearchParams({ query })}`);
      characters = Array.isArray(body.characters) ? body.characters : [];
    } else {
      const body = await this.request('POST', '/api/feed/recommended', {
        page_size: Math.max(limit, 10), options: { component_types: [3, 7, 8, 9, 10, 11] },
      }, this.feedBase);
      const contents = Array.isArray(body.contents) ? body.contents : [];
      characters = contents.map(item => asFields(item).character_item).filter(item => item !== undefined);
    }
    return characters.slice(0, limit).map(raw => {
      const character = asFields(raw);
      return {
        id: text(character.external_id),
        name: text(character.participant__name) || text(character.name),
        title: text(character.title),
        author: text(character.user__username) || text(asFields(character.author_info).username),
        interactions: Number(character.participant__num_interactions ?? character.num_interactions ?? 0) || 0,
      };
    }).filter(character => character.id && character.name);
  }

  async characterName(id: string): Promise<string> {
    const body = await this.request('POST', '/character/v1/get_character_info', { external_id: id });
    const raw = Array.isArray(body.character) ? body.character[0] : body.character;
    const name = text(asFields(raw).name);
    if (!name) throw new CaiError('unavailable', 'character name missing');
    return name;
  }

  private get(path: string) {
    return this.request('GET', path);
  }

  private async request(method: 'GET' | 'POST', path: string, payload?: unknown, base = this.base): Promise<Fields> {
    for (let attempt = 0; ; attempt++) {
      let response: Response;
      try {
        response = await this.fetchImpl(base + path, {
          method,
          headers: {
            accept: 'application/json',
            'content-type': 'application/json',
            authorization: `Token ${this.options.token}`,
            'user-agent': USER_AGENT,
            origin: 'https://character.ai',
            referer: 'https://character.ai/',
          },
          body: payload === undefined ? undefined : JSON.stringify(payload),
          signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
        });
      } catch (error) {
        if (error instanceof DOMException && error.name === 'TimeoutError') {
          throw new CaiError('timeout', `${method} ${path} timed out`);
        }
        if (attempt === 0) continue;
        throw new CaiError('unavailable', `${method} ${path}: ${error instanceof Error ? error.message : String(error)}`);
      }
      if (response.status === 401 || response.status === 403) throw new CaiError('account', `${method} ${path}: HTTP ${response.status}`);
      if (response.status === 429) throw new CaiError('rate_limited', `${method} ${path}: HTTP 429`);
      if (!response.ok) throw new CaiError('unavailable', `${method} ${path}: HTTP ${response.status}`);
      try {
        return asFields(await response.json());
      } catch {
        throw new CaiError('unavailable', `${method} ${path}: invalid JSON`);
      }
    }
  }
}

function asFields(value: unknown): Fields {
  return value && typeof value === 'object' && !Array.isArray(value) ? value as Fields : {};
}

function text(value: unknown): string {
  return typeof value === 'string' ? value.trim() : '';
}
