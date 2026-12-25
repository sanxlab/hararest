# The Go version of this server. It needs files of the whole repository:
#   docker build -f go/Dockerfile .
FROM docker.io/tailscale/tailscale@sha256:72c1e19e0aedca96b8533bbb0b4368564410ff20b17e53b804eb6c1f04a31be4 AS tailscale
FROM docker.io/library/node:22-bookworm-slim AS node

FROM docker.io/library/golang:1.26-bookworm AS build
RUN apt-get update && apt-get install -y --no-install-recommends \
    libcairo2-dev libpango1.0-dev libwebp-dev \
    && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY go/go.mod go/go.sum ./
RUN go mod download
COPY go ./
COPY vendor/quote-api/assets /assets
RUN mkdir -p /out/assets \
    && go build -trimpath -ldflags='-s -w' -o /out/hararest ./cmd/hararest \
    && go run ./cmd/emojis /out/assets/emojis.zip /assets/emoji/*.json.gz \
    && cp /assets/pattern_02.png /out/assets/pattern.png

FROM docker.io/library/debian:bookworm-slim
# ffmpeg converts for yt-dlp; Cairo, Pango and the fonts draw quotes.
RUN apt-get update && apt-get install -y --no-install-recommends \
    ca-certificates ffmpeg python3 python3-venv \
    tesseract-ocr tesseract-ocr-ind tesseract-ocr-eng \
    libcairo2 libpango-1.0-0 libpangocairo-1.0-0 libwebp7 \
    fontconfig fonts-noto-core fonts-noto-cjk fonts-noto-color-emoji fonts-dejavu-core \
    && rm -rf /var/lib/apt/lists/*
RUN python3 -m venv /opt/media-fallback \
    && /opt/media-fallback/bin/pip install --no-cache-dir cloudscraper==1.2.71 ytmusicapi==1.12.3
# yt-dlp finds the plugin for PO tokens in its own virtual environment, and
# runs YouTube's scripts with Node.js.
RUN python3 -m venv /opt/yt-dlp \
    && /opt/yt-dlp/bin/pip install --no-cache-dir 'yt-dlp[default]==2026.12.12' bgutil-ytdlp-pot-provider==2.0.2 \
    && ln -s /opt/yt-dlp/bin/yt-dlp /usr/local/bin/yt-dlp \
    && printf '%s\n' '--js-runtimes node' '--remote-components ejs:github' > /etc/yt-dlp.conf
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=tailscale /usr/local/bin/tailscale /usr/local/bin/tailscaled /app/
COPY --chmod=755 tailscale.sh /app/

WORKDIR /app
COPY public ./public
COPY src/modules/instagram/snapinsta_scraper.py ./src/modules/instagram/
COPY src/modules/youtube/ytmusic_lyrics.py ./src/modules/youtube/
COPY src/modules/avscan/avscan_scraper.py ./src/modules/avscan/
COPY --from=build /out ./

# Heroku may use any user ID, so everything that is written goes to /tmp.
ENV NODE_ENV=production \
    PORT=1337 \
    YTDLP_PATH=/usr/local/bin/yt-dlp \
    PYTHON_BIN=/opt/media-fallback/bin/python \
    YTDLP_COOKIES_PATH=/app/cookies/yt-dlp_cookies.txt \
    TMP_DIR=/tmp/hararest \
    XDG_CACHE_HOME=/tmp/hararest-cache
VOLUME ["/app/cookies"]
RUN useradd --uid 1000 --no-create-home hararest && install -d -o hararest /app/cookies
USER hararest
EXPOSE 1337
CMD ["/app/tailscale.sh", "/app/hararest"]
