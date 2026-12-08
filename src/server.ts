import app from './app';
import { config } from './config/default';
import logger from './utils/logger';
import { playerService } from './modules/player/player.route';
import { attachPlayerWebSocket } from './modules/player/player.websocket';
import { jobService } from './modules/jobs/jobs.route';
import { homeCookieSync } from './modules/youtube/youtube.cookie-sync';

const port = config.port;

const server = app.listen(port, () => {
  logger.info(`Server running in ${config.nodeEnv} mode on port ${port}`);
  if (!config.apiKeys.length && config.nodeEnv === 'production') {
    logger.warn('API_KEYS is not set; /api is open to anyone.');
  }
});
const closePlayer = attachPlayerWebSocket(server, playerService);
homeCookieSync.start();


// Graceful shutdown handler for Docker/Kubernetes container stop signals.
// Stops accepting new connections, waits for in-flight requests to finish,
// then exits cleanly. Force-kills after 10 seconds to prevent hanging.
const gracefulShutdown = (signal: string) => {
  logger.info(`${signal} received. Shutting down gracefully...`);
  closePlayer();
  const jobsClosed = jobService.close();
  server.close(async () => {
    await jobsClosed;
    await homeCookieSync.flush();
    homeCookieSync.stop();
    logger.info('All connections closed. Exiting.');
    process.exit(0);
  });

  // Force kill after 10 seconds if connections haven't drained
  setTimeout(() => {
    logger.error('Could not close connections in time. Forcefully shutting down.');
    process.exit(1);
  }, 10_000);
};

process.on('SIGTERM', () => gracefulShutdown('SIGTERM'));
process.on('SIGINT', () => gracefulShutdown('SIGINT'));


process.on('unhandledRejection', (err: Error) => {
  logger.error('UNHANDLED REJECTION! 💥 Shutting down...', { error: err.message, stack: err.stack });
  closePlayer();
  const jobsClosed = jobService.close();
  server.close(async () => {
    await jobsClosed;
    process.exit(1);
  });
});


process.on('uncaughtException', (err: Error) => {
  logger.error('UNCAUGHT EXCEPTION! 💥 Shutting down...', { error: err.message, stack: err.stack });
  process.exit(1);
});
