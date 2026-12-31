// Command hararest is the API server.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sanxlab/hararest/go/internal/app"
	"github.com/sanxlab/hararest/go/internal/config"
	"github.com/sanxlab/hararest/go/internal/homehelper"
	"github.com/sanxlab/hararest/go/internal/netguard"
)

func main() {
	if err := run(); err != nil {
		slog.Error("The server stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	if err := readEnvironmentFile(".env"); err != nil {
		return err
	}
	settings, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	level := slog.LevelDebug
	if settings.Production() {
		level = slog.LevelInfo
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	ctx, restart := context.WithCancel(context.Background())
	defer restart()
	// Never stopped: Heroku can send SIGTERM more than once, and a second one
	// must not cut the requests that shutDown waits for.
	ctx, _ = signal.NotifyContext(ctx, syscall.SIGTERM, syscall.SIGINT)

	service := app.New(settings, homehelper.New(os.Getenv), netguard.New(), restart)
	server := &http.Server{
		Handler:           service,
		ReadHeaderTimeout: 15 * time.Second,
		// Longer than Heroku's router keeps an idle connection, so the router is
		// the one that closes it.
		IdleTimeout: 95 * time.Second,
		ErrorLog:    slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
	listener, err := net.Listen("tcp", ":"+strconv.Itoa(settings.Port))
	if err != nil {
		return err
	}
	service.Start(ctx)
	slog.Info("Server running", "port", settings.Port, "environment", settings.Environment)

	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	return shutDown(server, service)
}

// shutDown stops accepting connections, lets requests finish and saves state.
// If that hangs, for example in a long download, it gives up after 10 s so the
// platform restarts a process that no longer serves.
func shutDown(server *http.Server, service *app.App) error {
	slog.Info("Shutting down gracefully...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		service.Interrupt()
		err := server.Shutdown(ctx)
		service.Close(ctx)
		done <- err
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return errors.New("could not close connections in time")
	}
}

// readEnvironmentFile sets variables for local runs; the real environment wins.
func readEnvironmentFile(path string) error {
	content, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for line := range strings.Lines(string(content)) {
		name, value, found := strings.Cut(strings.TrimSpace(line), "=")
		name = strings.TrimSpace(strings.TrimPrefix(name, "export "))
		if !found || strings.HasPrefix(name, "#") {
			continue
		}
		value = strings.TrimSpace(value)
		if size := len(value); size >= 2 && strings.ContainsRune(`"'`+"`", rune(value[0])) && value[0] == value[size-1] {
			value = value[1 : size-1]
		} else {
			value, _, _ = strings.Cut(value, " #")
		}
		if _, exists := os.LookupEnv(name); !exists {
			if err := os.Setenv(name, strings.TrimSpace(value)); err != nil {
				return err
			}
		}
	}
	return nil
}
