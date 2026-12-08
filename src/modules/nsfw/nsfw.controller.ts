import { queryInteger } from '../../utils/query';
import { Request, Response, NextFunction } from "express";
import { NsfwService } from "./nsfw.service";
import { AppError } from "../../utils/AppError";
import fs from "node:fs/promises";
import { generateNhentaiPdf } from "./nhentai-pdf.service";

const nsfwService = new NsfwService();

function parsePageIndex(value: unknown): number | undefined {
  if (value === undefined) return undefined;
  if (typeof value !== 'string' || !/^\d+$/.test(value)) {
    throw new AppError('Parameter "pid" must be an integer between 0 and 1000.', 400);
  }
  const number = Number(value);
  if (!Number.isSafeInteger(number) || number < 0 || number > 1000) {
    throw new AppError('Parameter "pid" must be an integer between 0 and 1000.', 400);
  }
  return number;
}

export const rule34Handler = async (req: Request, res: Response, next: NextFunction): Promise<void> => {
  try {
    const { tags, limit, pid } = req.query;
    if (!tags || typeof tags !== "string" || !tags.trim()) {
      return next(new AppError("Query parameter \"tags\" is required.", 400));
    }
    const limitNum = queryInteger(limit, 'limit', 10, 1000);
    const pidNum = parsePageIndex(pid);
    const data = pidNum !== undefined
      ? await nsfwService.getRule34(tags.trim(), limitNum, pidNum)
      : await nsfwService.getRule34(tags.trim(), limitNum);
    res.status(200).json({ status: "success", data });
  } catch (error) {
    next(error);
  }
};

export const danbooruHandler = async (req: Request, res: Response, next: NextFunction): Promise<void> => {
  try {
    const { tags, limit } = req.query;
    if (!tags || typeof tags !== "string") {
      return next(new AppError("Query parameter \"tags\" is required.", 400));
    }
    const limitNum = queryInteger(limit, 'limit', 10, 200);
    const data = await nsfwService.getDanbooru(tags as string, limitNum);
    res.status(200).json({ status: "success", data });
  } catch (error) {
    next(error);
  }
};

export const waifuimHandler = async (req: Request, res: Response, next: NextFunction): Promise<void> => {
  try {
    const { tag, nsfw } = req.query;
    if (!tag || typeof tag !== "string") {
      return next(new AppError("Query parameter \"tag\" is required.", 400));
    }
    if (nsfw !== undefined && nsfw !== "true" && nsfw !== "false") {
      return next(new AppError('Parameter "nsfw" must be true or false.', 400));
    }
    const isNsfw = nsfw !== "false";
    const data = await nsfwService.getWaifuIm(tag as string, isNsfw);
    res.status(200).json({ status: "success", data });
  } catch (error) {
    next(error);
  }
};

export const nhentaiGalleryHandler = async (req: Request, res: Response, next: NextFunction): Promise<void> => {
  try {
    const { id } = req.params;
    if (typeof id !== "string" || !/^[1-9]\d*$/.test(id)) {
      return next(new AppError("Path parameter \"id\" is required.", 400));
    }
    const data = await nsfwService.getNhentaiGallery(id as string);
    res.status(200).json({ status: "success", data });
  } catch (error) {
    next(error);
  }
};

export const nhentaiSearchHandler = async (req: Request, res: Response, next: NextFunction): Promise<void> => {
  try {
    const { query } = req.query;
    if (!query || typeof query !== "string") {
      return next(new AppError("Query parameter \"query\" is required.", 400));
    }
    const data = await nsfwService.searchNhentai(query as string);
    res.status(200).json({ status: "success", data });
  } catch (error) {
    next(error);
  }
};

export const purrbotHandler = async (req: Request, res: Response, next: NextFunction): Promise<void> => {
  try {
    const { category } = req.params;
    if (typeof category !== "string" || !/^[a-z][a-z0-9_-]*$/i.test(category)) {
      return next(new AppError("Path parameter \"category\" is required.", 400));
    }
    const data = await nsfwService.getPurrbot(category as string);
    res.status(200).json({ status: "success", data });
  } catch (error) {
    next(error);
  }
};

export const nhentaiPdfHandler = async (req: Request, res: Response, next: NextFunction): Promise<void> => {
  const { id } = req.params;
  if (typeof id !== "string" || !/^[1-9]\d*$/.test(id)) {
    return next(new AppError("Path parameter \"id\" harus berupa angka positif.", 400));
  }
  // Stop downloading pages as soon as the client goes away.
  const abort = new AbortController();
  const onClose = () => { if (!res.writableEnded) abort.abort(); };
  res.once('close', onClose);
  req.setTimeout(10 * 60_000);
  res.setTimeout(10 * 60_000);
  let file: Awaited<ReturnType<typeof generateNhentaiPdf>>;
  try {
    file = await generateNhentaiPdf(id, { signal: abort.signal });
  } catch (error) {
    res.off('close', onClose);
    if (!res.destroyed) next(error);
    return;
  }
  res.off('close', onClose);
  const remove = () => fs.rm(file.path, { force: true }).catch(() => undefined);
  if (res.destroyed) {
    await remove();
    return;
  }
  const safeTitle = file.title.replace(/[^\w\s.-]/g, '').trim().slice(0, 100) || `nhentai-${id}`;
  res.setHeader('X-Page-Count', file.pageCount);
  // download() sets Content-Type, Content-Length and an RFC 6266 filename.
  res.download(file.path, `${safeTitle}.pdf`, (error) => {
    void remove();
    if (error && !res.headersSent) next(error);
  });
};
