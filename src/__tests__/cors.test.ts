import supertest from 'supertest';
import app from '../app';

// The bot calls /api from a server, and the player and RPG pages are
// same-origin, so no other website has a reason to read a response.
describe('Cross-origin access', () => {
  const origin = 'https://evil.example';

  it.each(['/health', '/', '/api/wikipedia/search'])('does not let another website read %s', async (path) => {
    const response = await supertest(app).get(path).set('Origin', origin);
    expect(response.headers['access-control-allow-origin']).toBeUndefined();
  });

  it('does not approve a preflight for the API key header', async () => {
    const response = await supertest(app).options('/api/facebook').set('Origin', origin)
      .set('Access-Control-Request-Method', 'GET').set('Access-Control-Request-Headers', 'x-api-key');
    expect(Object.keys(response.headers).filter((name) => name.startsWith('access-control-'))).toEqual([]);
  });
});
