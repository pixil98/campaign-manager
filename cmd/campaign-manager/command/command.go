package command

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/pixil98/campaign-manager/internal/authentik"
	"github.com/pixil98/campaign-manager/internal/campaign"
	"github.com/pixil98/campaign-manager/internal/web"
)

const (
	// convergeInterval is how often the cleanup pass runs, after once at
	// startup.
	convergeInterval  = time.Minute
	readHeaderTimeout = 10 * time.Second
	shutdownTimeout   = 10 * time.Second

	logKeyError  = "error"
	logKeyListen = "listen"
)

// Run reads the settings with lookupEnv, which works like os.LookupEnv, and
// serves the website and runs the cleanup pass until ctx ends or the website
// fails. Then it stops both and returns.
func Run(ctx context.Context, lookupEnv func(string) (string, bool)) error {
	cfg, err := configFromEnv(lookupEnv)
	if err != nil {
		return err
	}
	logger := slog.Default()

	client := authentik.NewServiceAccountClient(ctx, cfg.tokenURL, cfg.apiClientId, cfg.tokenFile)
	store, err := authentik.NewStore(cfg.authentikURL, client)
	if err != nil {
		return fmt.Errorf("building the authentik store: %w", err)
	}
	svc, err := campaign.NewService(store)
	if err != nil {
		return fmt.Errorf("building the campaign service: %w", err)
	}
	login, err := web.NewLogin(ctx, cfg.oidcIssuer, cfg.oidcClientId, cfg.oidcClientSecret, cfg.redirectURL, logger)
	if err != nil {
		return fmt.Errorf("setting up logins: %w", err)
	}
	handler, err := web.NewHandler(svc, login, logger)
	if err != nil {
		return fmt.Errorf("building the website: %w", err)
	}

	server := &http.Server{Addr: cfg.listenAddr, Handler: handler, ReadHeaderTimeout: readHeaderTimeout}
	logger.Info("campaign-manager starting", logKeyListen, cfg.listenAddr)
	return serve(ctx, server, func(ctx context.Context) { converge(ctx, svc, logger) })
}

// serve runs server, and work beside it, until ctx ends or server fails.
// Then it stops work, shuts server down and waits for both.
func serve(ctx context.Context, server *http.Server, work func(context.Context)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var running sync.WaitGroup
	running.Go(func() { work(ctx) })
	// Buffered so the server can fail after serve stops listening.
	failed := make(chan error, 1)
	running.Go(func() {
		if err := server.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("serving on %q: %w", server.Addr, err)
		}
	})

	var err error
	select {
	case err = <-failed:
	case <-ctx.Done():
	}
	cancel()
	// ctx is done by now; shutting down still gets its own time.
	shutdownCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer stop()
	if shutdownErr := server.Shutdown(shutdownCtx); shutdownErr != nil {
		err = errors.Join(err, shutdownErr)
	}
	running.Wait()
	return err
}

// converge runs svc's cleanup pass now and every convergeInterval until ctx
// ends, logging what it reports.
func converge(ctx context.Context, svc *campaign.Service, logger *slog.Logger) {
	ticker := time.NewTicker(convergeInterval)
	defer ticker.Stop()
	for {
		if err := svc.Converge(ctx); err != nil && ctx.Err() == nil {
			logger.WarnContext(ctx, "the cleanup pass found problems", logKeyError, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
