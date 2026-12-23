import supertest from 'supertest';
import app from '../app';

// Every user of the bot shares its one address, so this budget is for the whole bot.
it('accepts 30 downloads a minute from one address, across all platforms', async () => {
  // Validation turns these away, so no platform is contacted.
  const paths = ['/api/tiktok/user?username=!', '/api/youtube/info', '/api/facebook'];
  const statuses: number[] = [];
  for (let i = 0; i < 31; i++) statuses.push((await supertest(app).get(paths[i % paths.length])).status);

  expect(statuses.slice(0, 30)).toEqual(Array(30).fill(400));
  expect(statuses[30]).toBe(429);
});
