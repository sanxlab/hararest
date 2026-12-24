/**
 * Variables that yt-dlp, FFmpeg, Tesseract and the Python scrapers may need:
 * finding programs, caches, certificates, language data and a local proxy.
 */
const PASSED_ON = [
  'PATH', 'HOME', 'TMPDIR', 'TZ', 'LANG', 'LC_ALL', 'LC_CTYPE',
  'XDG_CACHE_HOME', 'XDG_CONFIG_HOME',
  'SSL_CERT_FILE', 'SSL_CERT_DIR', 'TESSDATA_PREFIX',
  'HTTP_PROXY', 'HTTPS_PROXY', 'ALL_PROXY', 'NO_PROXY',
  'http_proxy', 'https_proxy', 'all_proxy', 'no_proxy',
];

/**
 * Environment for a child process. Node passes on everything by default, which
 * would hand every API key and token to programs that parse untrusted pages and
 * files. New secrets stay out without having to be listed here.
 */
export function childEnv(extra: NodeJS.ProcessEnv = {}): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = {};
  for (const name of PASSED_ON) {
    if (process.env[name] !== undefined) env[name] = process.env[name];
  }
  return { ...env, ...extra };
}
