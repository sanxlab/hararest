// Package app puts the endpoints of this server together.
package app

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/sanxlab/hararest/go/internal/avscan"
	"github.com/sanxlab/hararest/go/internal/bilibili"
	"github.com/sanxlab/hararest/go/internal/brave"
	"github.com/sanxlab/hararest/go/internal/cai"
	"github.com/sanxlab/hararest/go/internal/clientip"
	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/facebook"
	"github.com/sanxlab/hararest/go/internal/googlelens"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/instagram"
	"github.com/sanxlab/hararest/go/internal/jobs"
	"github.com/sanxlab/hararest/go/internal/keepawake"
	"github.com/sanxlab/hararest/go/internal/limiter"
	"github.com/sanxlab/hararest/go/internal/netguard"
	"github.com/sanxlab/hararest/go/internal/nsfw"
	"github.com/sanxlab/hararest/go/internal/ocr"
	"github.com/sanxlab/hararest/go/internal/pinterest"
	"github.com/sanxlab/hararest/go/internal/pixiv"
	"github.com/sanxlab/hararest/go/internal/player"
	"github.com/sanxlab/hararest/go/internal/quote"
	"github.com/sanxlab/hararest/go/internal/rpg"
	"github.com/sanxlab/hararest/go/internal/threads"
	"github.com/sanxlab/hararest/go/internal/tiktok"
	"github.com/sanxlab/hararest/go/internal/twitter"
	"github.com/sanxlab/hararest/go/internal/web"
	"github.com/sanxlab/hararest/go/internal/wikipedia"
	"github.com/sanxlab/hararest/go/internal/xiaohongshu"
	"github.com/sanxlab/hararest/go/internal/youtube"
)

const megabyte = 1 << 20

// App is the whole server without its listener.
type App struct {
	handler http.Handler
	queue   *jobs.Service
	youtube *youtube.Service
	player  *player.Service
	cai     *cai.Service
	bot     string // Its address, if there is one.
}

// New builds the server. restart asks for a graceful restart of the process.
func New(settings config.Config, helper *homehelper.Helper, client *netguard.Client, restart func()) *App {
	clients := clientip.Resolver(settings.TrustProxyHops)
	origin := web.OriginCheck{Enabled: settings.RequireCloudflare, Secrets: settings.OriginSecrets, Clients: clients}
	// Python scrapers and yt-dlp metadata calls each cost a process and tens of
	// MB. YouTube downloads keep their own limit. A queued request waits at most
	// 60 s, well inside the bot's request budget.
	processes := limiter.New(settings.ScraperConcurrency, 8, time.Minute)

	queue := jobs.New(jobs.DefaultLimits, filepath.Join(settings.YouTube.TmpDir, "jobs"))
	videos := youtube.New(youtube.Options{
		Settings: settings.YouTube, Python: settings.Python, LyricsScript: settings.LyricsScript,
		Client: client, Helper: helper, Restart: restart,
	})
	songs := player.New(videos, settings.PlayerPublicURL)
	chats := cai.New(settings.CAIToken, queue)
	app := &App{queue: queue, youtube: videos, player: songs, cai: chats, bot: settings.RPGUpstreamURL}

	limit := func(max int, message string) web.Middleware {
		return web.RateLimit{Max: max, Window: time.Minute, Message: message, Clients: clients}.Middleware()
	}
	// Every platform shares one download budget per client.
	general := limit(60, "Too many requests, please try again later.")
	downloads := limit(30, "Download rate limit exceeded. Please wait before trying again.")
	polling := limit(360, "Terlalu sering mengecek status job. Coba lagi nanti.")
	chatting := limit(240, "Terlalu banyak permintaan c.ai. Coba lagi sebentar lagi.")

	// The bot calls from a server and every page is same-origin, so there are no
	// CORS headers. All of /api belongs to the bot; the player, /rpg and /health
	// are public.
	public := []web.Middleware{web.CloudflareOnly(origin), web.SecurityHeaders}
	api := append(public[:2:2], web.APIKey(settings.APIKeys), web.JSONBody)
	ordinary := append(api[:4:4], general, web.ValidateQuery)
	platform := func(name string, routes []web.Route, checks ...web.Middleware) web.Group {
		return web.Group{Prefix: "/api/" + name, Use: append(append(ordinary[:6:6], downloads), checks...), Routes: routes}
	}
	from := func(hosts ...string) web.Middleware { return web.PublicURL(client, hosts...) }

	website := rpg.Group(rpg.Options{
		Upstream: settings.RPGUpstreamURL, Secret: settings.RPGGatewaySecret, Assets: "public/rpg", Clients: clients,
	})
	website.Use = append(public[:2:2], website.Use...)

	server := web.NewServer(
		web.Group{Use: public, Routes: []web.Route{
			{Method: "GET", Path: "/", Handler: now},
			{Method: "GET", Path: "/health", Handler: health(time.Now())},
		}},
		website,
		web.Group{Prefix: "/api/jobs", Use: append(api[:4:4], polling), Routes: queue.Routes()},
		web.Group{Prefix: "/api/cai", Use: append(api[:4:4], chatting), Routes: chats.Routes()},
		web.Group{Prefix: "/api/youtube", Use: append(api[:4:4], general, downloads), Routes: []web.Route{
			{Method: "POST", Path: "/jobs", Handler: videos.CreateJob(queue)},
		}},
		web.Group{Prefix: "/api/player", Use: append(api[:4:4], general, downloads), Routes: []web.Route{
			{Method: "POST", Path: "/jobs", Handler: songs.CreateJob(queue)},
		}},
		web.Group{Prefix: "/api", Use: ordinary},
		platform("youtube", videos.Routes(), from("youtube.com", "youtu.be")),
		platform("facebook", facebook.New(client, helper, settings.YouTube.Path, processes).Routes(), from("facebook.com", "fb.watch", "fb.gg")),
		platform("instagram", instagram.New(client, helper, settings.YouTube.Path, settings.Python, settings.InstagramScript, processes).Routes(),
			from("instagram.com", "instagr.am")),
		platform("tiktok", tiktok.New(client, settings.YouTube.Path, processes).Routes(), from("tiktok.com")),
		platform("xiaohongshu", xiaohongshu.New(client).Routes(), from("xiaohongshu.com", "xhslink.com")),
		platform("bilibili", bilibili.New(client, helper, settings.BilibiliSession).Routes(), from("bilibili.com", "b23.tv", "bili2233.cn")),
		platform("twitter", twitter.New(client).Routes(), from("twitter.com", "x.com")),
		platform("threads", threads.New(client).Routes(), from("threads.net", "threads.com")),
		platform("pinterest", pinterest.New(client).Routes(), from("pinterest.com", "pin.it")),
		platform("pixiv", pixiv.New(client).Routes(), from("pixiv.net")),
		platform("ocr", ocr.New().Routes(), web.ImageBody(15*megabyte)),
		platform("google-lens", googlelens.New(settings.Lens, settings.Production(), queue).Routes(), web.ImageBody(10*megabyte)),
		platform("avscan", avscan.New(client, settings.Python, settings.AVScanScript, processes).Routes(), web.ImageBody(15*megabyte)),
		platform("quote", quote.New(client, "assets").Routes()),
		platform("nsfw", nsfw.New(client, settings.Rule34).Routes()),
		platform("player", songs.Routes()),
		web.Group{Prefix: "/api/brave", Use: ordinary, Routes: brave.New(client, settings.BraveKey).Routes()},
		web.Group{Prefix: "/api/wikipedia", Use: ordinary, Routes: wikipedia.New(client).Routes()},
		web.Group{Prefix: "/player", Use: public, Routes: songs.Pages()},
	)
	sockets := songs.WebSocket(origin)
	app.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			sockets.ServeHTTP(w, r)
			return
		}
		server.ServeHTTP(w, r)
	})
	return app
}

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.handler.ServeHTTP(w, r) }

// Start begins the background work. The visits to the bot end with ctx, the rest
// with Close.
func (a *App) Start(ctx context.Context) {
	a.youtube.Start()
	if a.bot != "" {
		go keepawake.Visit(ctx, &http.Client{}, a.bot)
	}
}

// Interrupt ends what would keep connections open for long. Requests that are
// being answered may finish.
func (a *App) Interrupt() {
	a.player.Close()
	a.cai.Close()
}

// Close cancels the jobs and saves the cookies.
func (a *App) Close(ctx context.Context) {
	a.queue.Close()
	a.youtube.Close(ctx)
	slog.Info("All connections closed. Exiting.")
}

func now(w http.ResponseWriter, r *http.Request) error {
	return web.Send(w, r, http.StatusOK, "text/html; charset=utf-8", []byte(web.ISOTime(time.Now())))
}

func health(started time.Time) web.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		return web.JSON(w, r, http.StatusOK, struct {
			Status    string  `json:"status"`
			Message   string  `json:"message"`
			Timestamp string  `json:"timestamp"`
			Uptime    float64 `json:"uptime"`
		}{"success", "Server is healthy", web.ISOTime(time.Now()), time.Since(started).Seconds()})
	}
}
