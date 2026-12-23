import app from './app';
import { config } from './config/default';
import logger from './utils/logger';
import { playerService } from './modules/player/player.route';
import { attachPlayerWebSocket } from './modules/player/player.websocket';
import { createOriginCheck } from './middlewares/originGuard';
import { jobService } from './modules/jobs/jobs.route';
import { caiService } from './modules/cai/cai.route';
import { homeCookieSync } from './modules/youtube/youtube.cookie-sync';
import { createShutdown } from './utils/shutdown';

const port = config.port;

const server = app.listen(port, () => {
  logger.info(`Server running in ${config.nodeEnv} mode on port ${port}`);
});
const closePlayer = attachPlayerWebSocket(
  server,
  playerService,
  createOriginCheck(config.requireCloudflare, config.originSecrets),
);
homeCookieSync.start();


const shutdown = createShutdown({
  server,
  closePlayer,
  closeJobs: () => {
    // Fails waiting chats at once instead of holding shutdown until they time out.
    caiService?.close();
    return jobService.close();
  },
  flushCookies: () => homeCookieSync.flush(),
  stopCookies: () => homeCookieSync.stop(),
  exit: (code) => process.exit(code),
  log: { info: (message) => logger.info(message), error: (message, meta) => logger.error(message, meta) },
});

process.on('SIGTERM', () => shutdown('SIGTERM', 0));
process.on('SIGINT', () => shutdown('SIGINT', 0));

process.on('unhandledRejection', (reason: unknown) => {
  const error = reason instanceof Error ? reason : new Error(String(reason));
  logger.error('UNHANDLED REJECTION! 💥 Shutting down...', { error: error.message, stack: error.stack });
  shutdown('unhandledRejection', 1);
});

// Process state is unknown after a synchronous throw: exit at once.
process.on('uncaughtException', (err: Error) => {
  logger.error('UNCAUGHT EXCEPTION! 💥 Shutting down...', { error: err.message, stack: err.stack });
  process.exit(1);
});
