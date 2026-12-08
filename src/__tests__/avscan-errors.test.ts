import { execFile } from 'child_process';
import logger from '../utils/logger';
import { AvscanService } from '../modules/avscan/avscan.service';

jest.mock('child_process', () => ({ ...jest.requireActual('child_process'), execFile: jest.fn() }));
const mockExecFile = execFile as unknown as jest.Mock;

function failWith(failure: { stderr?: string; message?: string; killed?: boolean; code?: string | number }) {
  mockExecFile.mockImplementation((_file, _args, _options, callback) => {
    callback(Object.assign(new Error(failure.message ?? 'Command failed'), failure), { stdout: '', stderr: failure.stderr ?? '' });
  });
}
const scraperError = (message: string) => JSON.stringify({ status: 'error', message });
const search = () => new AvscanService().search(Buffer.alloc(100, 1));

beforeEach(() => jest.spyOn(logger, 'warn').mockImplementation(() => logger));
afterEach(() => jest.restoreAllMocks());

it.each([
  ['rate limit', scraperError('AVScan rate limit exceeded. Please try again later.'), 429],
  ['corrupt image', scraperError('Image data is too small or corrupt.'), 400],
  ['Cloudflare block', scraperError('AVScan request was blocked by Cloudflare.'), 502],
  ['upstream HTTP status', scraperError('AVScan returned HTTP status 500.'), 502],
])('maps a %s to a fixed public message', async (_name, stderr, status) => {
  failWith({ stderr });
  const error = await search().catch((e) => e);
  expect(error.statusCode).toBe(status);
  expect(error.message).not.toBe(JSON.parse(stderr).message);
});

it.each([
  ['a temporary file path', scraperError('Image file not found: /tmp/avscan-1700000000-abcdef.img')],
  ['a raw connection exception', scraperError("AVScan connection failed: HTTPSConnectionPool(host='avscan.cc', port=443): Max retries exceeded")],
  ['an unexpected exception', scraperError("Unexpected error: [Errno 2] No such file or directory: '/app/secret'")],
  ['a Python traceback', 'Traceback (most recent call last):\n  File "/app/src/modules/avscan/avscan_scraper.py", line 1'],
])('never returns %s to the client', async (_name, stderr) => {
  failWith({ stderr });
  const error = await search().catch((e) => e);
  expect(error.statusCode).toBe(502);
  expect(error.message).toBe('AVScan sedang tidak tersedia. Coba lagi nanti.');
  // The detail stays in the server log for debugging.
  expect(logger.warn).toHaveBeenCalledWith('AVScan scraper failed', expect.objectContaining({ reason: 'scraper_failed' }));
});

it('hides the command line when the process fails without stderr', async () => {
  failWith({ message: 'Command failed: python /app/src/modules/avscan/avscan_scraper.py /tmp/avscan-1.img' });
  const error = await search().catch((e) => e);
  expect(error.message).not.toContain('/app/');
  expect(error.message).not.toContain('/tmp/');
});

it('reports a killed or timed-out scraper as 504', async () => {
  failWith({ killed: true, message: 'Command failed' });
  await expect(search()).rejects.toMatchObject({ statusCode: 504, message: 'AVScan tidak merespons tepat waktu. Coba lagi nanti.' });
});
