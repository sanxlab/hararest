// Package keepawake keeps the WhatsApp bot running. Heroku puts an Eco dyno to
// sleep after 30 minutes without web requests, and a sleeping bot answers nobody.
package keepawake

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	pause    = 10 * time.Minute // A failed visit or two does not matter.
	patience = 30 * time.Second // A bot that was asleep takes a while to start.
)

// Visit opens the health page of the bot at address again and again, until ctx
// ends.
func Visit(ctx context.Context, client *http.Client, address string) {
	ticker := time.NewTicker(pause)
	defer ticker.Stop()
	for {
		if err := visit(ctx, client, strings.TrimSuffix(address, "/")+"/health"); err != nil && ctx.Err() == nil {
			slog.Warn("The bot did not answer", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func visit(ctx context.Context, client *http.Client, page string) error {
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, page, nil)
	if err != nil {
		return err
	}
	answer, err := client.Do(request)
	if err != nil {
		return err
	}
	answer.Body.Close()
	if answer.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d", answer.StatusCode)
	}
	return nil
}
