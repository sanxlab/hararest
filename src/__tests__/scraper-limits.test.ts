import { execFile } from 'child_process';
import { AppError } from '../utils/AppError';
import { scraperProcesses } from '../utils/scraperProcesses';
import { AvscanService } from '../modules/avscan/avscan.service';
import { FacebookService } from '../modules/facebook/facebook.service';
import { InstagramService } from '../modules/instagram/instagram.service';

jest.mock('child_process', () => ({ ...jest.requireActual('child_process'), execFile: jest.fn() }));
const mockExecFile = execFile as unknown as jest.Mock;
const busy = () => new AppError('Server sedang memproses banyak permintaan. Coba lagi sebentar lagi.', 503);

afterEach(() => jest.restoreAllMocks());

it('runs every scraper subprocess through the shared limiter', async () => {
  const run = jest.spyOn(scraperProcesses, 'run');
  mockExecFile.mockImplementation((_file, _args, _options, callback) => {
    callback(null, { stdout: JSON.stringify({ results: [] }), stderr: '' });
  });
  await new AvscanService().search(Buffer.alloc(100, 1));
  expect(run).toHaveBeenCalledTimes(1);
});

it('reports a busy limiter as 503 from AVScan instead of a scraper failure', async () => {
  jest.spyOn(scraperProcesses, 'run').mockRejectedValue(busy());
  await expect(new AvscanService().search(Buffer.alloc(100, 1))).rejects.toMatchObject({
    statusCode: 503,
    message: expect.stringContaining('sedang memproses'),
  });
  expect(mockExecFile).not.toHaveBeenCalled();
});

it('reports a busy limiter as 503 from Instagram after both extractors are refused', async () => {
  jest.spyOn(scraperProcesses, 'run').mockRejectedValue(busy());
  await expect(new InstagramService().getMediaInfo('https://instagram.com/p/abc123/')).rejects.toMatchObject({
    statusCode: 503,
  });
});

it('keeps the 503 from the Facebook extractors', async () => {
  jest.spyOn(scraperProcesses, 'run').mockRejectedValue(busy());
  const service = new FacebookService();
  await expect(service['getVideoInfoFromFDown']('https://www.facebook.com/watch/?v=1')).rejects.toMatchObject({ statusCode: 503 });
  await expect(service['getVideoInfoFromYtDlp']('https://www.facebook.com/watch/?v=1')).rejects.toMatchObject({ statusCode: 503 });
});
