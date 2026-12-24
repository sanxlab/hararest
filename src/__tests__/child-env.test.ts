import fs from 'fs';
import os from 'os';
import path from 'path';
import sharp from 'sharp';
import ts from 'typescript';
import { childEnv } from '../utils/childEnv';
import { AvscanService } from '../modules/avscan/avscan.service';
import { OcrService } from '../modules/ocr/ocr.service';

const original = process.env;
const secrets = {
  API_KEYS: 'secret-api-keys', HOME_HELPER_TOKEN: 'secret-helper', CAI_TOKEN: 'secret-cai',
  TAILSCALE_AUTHKEY: 'secret-tailscale', YTDLP_COOKIES_BASE64: 'secret-cookies', SOME_FUTURE_TOKEN: 'secret-future',
};
let dir: string;

beforeEach(() => {
  dir = fs.mkdtempSync(path.join(os.tmpdir(), 'child-env-'));
  // Replace the real environment: a failing assertion prints what it compared.
  process.env = { PATH: original.PATH, HOME: dir, LANG: 'C.UTF-8', ...secrets };
});
afterEach(() => {
  process.env = original;
  fs.rmSync(dir, { recursive: true, force: true });
});

/**
 * A stand-in program that reports whose environment it got, how many secrets
 * were in it, and OMP_THREAD_LIMIT. It never prints the environment itself.
 */
const REPORT = `[ "$HOME" = "$(dirname "$0")" ] && echo limited || echo inherited; env | grep -c secret-; echo "$OMP_THREAD_LIMIT"`;
function fakeProgram(name: string, body: string): string {
  const file = path.join(dir, name);
  fs.writeFileSync(file, `#!/bin/sh\n${body}\n`, { mode: 0o755 });
  return file;
}

it('passes on only what command-line tools need', () => {
  process.env.PATH = '/usr/bin';
  process.env.XDG_CACHE_HOME = '/tmp/cache';
  const env = childEnv({ OMP_THREAD_LIMIT: '1' });
  expect(env).toMatchObject({ PATH: '/usr/bin', XDG_CACHE_HOME: '/tmp/cache', OMP_THREAD_LIMIT: '1' });
  expect(env).not.toHaveProperty('TZ');
  expect(JSON.stringify(env)).not.toContain('secret-');
});

it('hides the server secrets from tesseract', async () => {
  fakeProgram('tesseract', `cat >/dev/null; ${REPORT}`);
  process.env.PATH = `${dir}:${process.env.PATH}`;
  const image = await sharp({ create: { width: 8, height: 8, channels: 3, background: 'white' } }).png().toBuffer();
  await expect(new OcrService().extractText(image)).resolves.toBe('limited\n0\n1');
});

it('hides the server secrets from the Python scrapers', async () => {
  process.env.PYTHON_BIN = fakeProgram('python', `{ ${REPORT}; } > "$(dirname "$0")/seen"; echo '{"results":[]}'`);
  await expect(new AvscanService().search(Buffer.alloc(100, 1))).resolves.toEqual({ results: [] });
  expect(fs.readFileSync(path.join(dir, 'seen'), 'utf8').trim()).toBe('limited\n0');
});

// Node hands the whole environment to a child unless told otherwise, so every
// call has to name it. This also catches calls added later.
it('gives every child process a limited environment', () => {
  const starters = new Set(['execFile', 'execFilePromise', 'spawn', 'exec', 'execPromise', 'fork', 'execSync', 'execFileSync', 'spawnSync']);
  const src = path.resolve(__dirname, '..');
  const files = (fs.readdirSync(src, { recursive: true }) as string[])
    .filter((file) => file.endsWith('.ts') && !file.startsWith('__'));
  const calls: string[] = [], unsafe: string[] = [];
  for (const file of files) {
    const text = fs.readFileSync(path.join(src, file), 'utf8');
    if (!/['"](?:node:)?child_process['"]/.test(text)) continue;
    const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
    const visit = (node: ts.Node): void => {
      if (ts.isCallExpression(node) && starters.has(node.expression.getText(source))) {
        const where = `${file}:${source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1}`;
        calls.push(where);
        const options = node.arguments.find(ts.isObjectLiteralExpression);
        const env = options?.properties.find((property) => property.name?.getText(source) === 'env');
        if (!env || !ts.isPropertyAssignment(env) || !env.initializer.getText(source).startsWith('childEnv(')) unsafe.push(where);
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  expect(calls.length).toBeGreaterThanOrEqual(10);
  expect(unsafe).toEqual([]);
});
