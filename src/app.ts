import { config } from './config/default';
import express from "express";
import helmet from "helmet";
import { errorHandler } from "./middlewares/error.middleware";
import { ssrfProtect } from "./middlewares/ssrf.middleware";
import { apiLimiter, caiLimiter, downloadLimiter, jobStatusLimiter } from "./middlewares/ratelimit.middleware";
import { AppError } from "./utils/AppError";
import { createApiKeyAuth } from './middlewares/apikey.middleware';
import { cloudflareOnly } from './middlewares/originGuard';

import { validateQuery } from './middlewares/query.middleware';
import { jobRoutes } from './modules/jobs/jobs.route';
import caiRouter from './modules/cai/cai.route';

const app = express();
app.set('trust proxy', config.trustProxyHops);

// Turn away requests that skip our Cloudflare zone (everything but /health).
app.use(cloudflareOnly(config.requireCloudflare, config.originSecrets));
app.use(helmet());
// RPG uses same-origin cookies and its own small JSON body limit.
import { rpgRouter } from './modules/rpg/rpg.route';
app.use('/rpg', rpgRouter);

// No CORS headers: the bot calls from a server and every page is same-origin.
// Every /api route, including job polling and downloads, belongs to the bot.
// The player page, its WebSocket, /rpg and /health stay public.
app.use('/api', createApiKeyAuth(config.apiKeys));
app.use(express.json());

app.use('/api/jobs', jobStatusLimiter, jobRoutes.statusRouter);
app.post('/api/youtube/jobs', apiLimiter, downloadLimiter, jobRoutes.createDownload);
app.post('/api/player/jobs', apiLimiter, downloadLimiter, jobRoutes.createPlayer);

// Mounted before the shared apiLimiter so chats use caiLimiter's budget only.
app.use('/api/cai', caiLimiter, caiRouter);
app.use("/api", apiLimiter, validateQuery);

import healthRouter from "./modules/health/health.route";
import youtubeRouter from "./modules/youtube/youtube.route";
import facebookRouter from "./modules/facebook/facebook.route";
import instagramRouter from "./modules/instagram/instagram.route";
import tiktokRouter from "./modules/tiktok/tiktok.route";
import xiaohongshuRouter from "./modules/xiaohongshu/xiaohongshu.route";
import bilibiliRouter from './modules/bilibili/bilibili.route';
import { BILIBILI_HOSTS } from './modules/bilibili/bilibili.service';
import twitterRouter from "./modules/twitter/twitter.route";
import threadsRouter from "./modules/threads/threads.route";
import ocrRouter from "./modules/ocr/ocr.route";
import pinterestRouter from "./modules/pinterest/pinterest.route";
import pixivRouter from "./modules/pixiv/pixiv.route";
import braveRouter from "./modules/brave/brave.route";
import wikipediaRouter from "./modules/wikipedia/wikipedia.route";
import quoteRouter from "./modules/quote/quote.route";
import nsfwRouter from "./modules/nsfw/nsfw.route";
import { playerApiRouter, playerPageRouter } from './modules/player/player.route';
import googleLensRouter from './modules/google-lens/google-lens.route';
import avscanRouter from './modules/avscan/avscan.route';

app.use("/health", healthRouter);
app.use("/api/youtube", downloadLimiter, ssrfProtect(["youtube.com", "youtu.be"]), youtubeRouter);
app.use("/api/facebook", downloadLimiter, ssrfProtect(["facebook.com", "www.facebook.com", "fb.watch", "fb.gg"]), facebookRouter);
app.use("/api/instagram", downloadLimiter, ssrfProtect(["instagram.com", "www.instagram.com", "instagr.am"]), instagramRouter);
app.use("/api/tiktok", downloadLimiter, ssrfProtect(["tiktok.com", "www.tiktok.com", "vt.tiktok.com", "vm.tiktok.com"]), tiktokRouter);
app.use("/api/xiaohongshu", downloadLimiter, ssrfProtect(["xiaohongshu.com", "www.xiaohongshu.com", "xhslink.com"]), xiaohongshuRouter);
app.use('/api/bilibili', downloadLimiter, ssrfProtect(BILIBILI_HOSTS), bilibiliRouter);
app.use("/api/twitter", downloadLimiter, ssrfProtect(["twitter.com", "www.twitter.com", "x.com", "www.x.com"]), twitterRouter);
app.use("/api/threads", downloadLimiter, ssrfProtect(["threads.net", "threads.com"]), threadsRouter);
app.use("/api/pinterest", downloadLimiter, ssrfProtect(["pinterest.com", "www.pinterest.com", "id.pinterest.com", "pin.it"]), pinterestRouter);
app.use("/api/pixiv", downloadLimiter, ssrfProtect(["pixiv.net", "www.pixiv.net"]), pixivRouter);
app.use("/api/ocr", downloadLimiter, express.raw({ type: ["image/jpeg", "image/png", "image/webp"], limit: "15mb" }), ocrRouter);
app.use("/api/google-lens", downloadLimiter, express.raw({ type: ["image/jpeg", "image/png", "image/webp"], limit: "10mb" }), googleLensRouter);
app.use("/api/avscan", downloadLimiter, express.raw({ type: ["image/jpeg", "image/png", "image/webp"], limit: "15mb" }), avscanRouter);
app.use("/api/brave", braveRouter);
app.use("/api/wikipedia", wikipediaRouter);
app.use('/api/quote', downloadLimiter, quoteRouter);
app.use("/api/nsfw", downloadLimiter, nsfwRouter);
app.use('/api/player', downloadLimiter, playerApiRouter);
app.use('/player', playerPageRouter);

app.get("/", (req, res) => {
  res.send(new Date().toISOString());
});

app.use((req, res, next) => {
  next(new AppError(`Can't find ${req.originalUrl} on this server!`, 404));
});

app.use(errorHandler);

export default app;
