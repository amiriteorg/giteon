// Command giteond is Giteon's control plane: signing in, the API, the pages, health and readiness.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/amiriteorg/giteon/db"
	"github.com/amiriteorg/giteon/internal/agents"
	"github.com/amiriteorg/giteon/internal/api"
	"github.com/amiriteorg/giteon/internal/auth"
	"github.com/amiriteorg/giteon/internal/changes"
	"github.com/amiriteorg/giteon/internal/config"
	"github.com/amiriteorg/giteon/internal/forge"
	"github.com/amiriteorg/giteon/internal/gateway"
	"github.com/amiriteorg/giteon/internal/health"
	"github.com/amiriteorg/giteon/internal/tasks"
	"github.com/amiriteorg/giteon/internal/web"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	command := "serve"
	if len(os.Args) > 1 {
		command = os.Args[1]
	}
	var err error
	switch command {
	case "serve":
		err = serve(log)
	case "healthcheck":
		err = healthcheck()
	default:
		err = fmt.Errorf("unknown command %q (want serve or healthcheck)", command)
	}
	if err != nil {
		log.Error("giteond stopped", "command", command, "error", err)
		os.Exit(1)
	}
}

func serve(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return err
	}
	pool, err := openDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	app, err := assemble(cfg, pool, log)
	if err != nil {
		return err
	}
	looking := make(chan struct{})
	go func() { app.changes.Run(ctx); close(looking) }()
	defer func() { stop(); <-looking }()
	go func() {
		for {
			if err := errors.Join(app.people.Sweep(ctx), app.changes.Sweep(ctx), app.agents.Sweep(ctx)); err != nil && ctx.Err() == nil {
				log.Warn("could not delete what has run out", "error", err)
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Hour):
			}
		}
	}()
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}

	failed := make(chan error, 1)
	go func() { failed <- srv.ListenAndServe() }()
	log.Info("giteond listening", "address", cfg.Listen)

	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}

// giteond is everything that serves, and the parts that also work by themselves.
type giteond struct {
	http.Handler
	people  *auth.Service
	changes *changes.Service
	agents  *agents.Service
}

func assemble(cfg config.Config, pool *pgxpool.Pool, log *slog.Logger) (*giteond, error) {
	forgejo := forge.New(cfg.ForgejoURL, cfg.ForgejoPublicURL, cfg.OAuthClientID, cfg.OAuthClientSecret,
		cfg.URL.JoinPath("auth/callback").String())
	people, err := auth.New(pool, forgejo, cfg.TokenKey)
	if err != nil {
		return nil, err
	}
	followed, err := changes.New(pool, forgejo, changes.Reader{Name: cfg.ReaderName, Token: cfg.ReaderToken}, cfg.WebhookURL.String(), cfg.TokenKey, log)
	if err != nil {
		return nil, err
	}
	working, err := agents.New(pool, forgejo, people, cfg.TokenKey)
	if err != nil {
		return nil, err
	}
	given, err := tasks.New(pool, forgejo, working, cfg.URL, cfg.TokenKey, log)
	if err != nil {
		return nil, err
	}

	app := http.NewServeMux()
	api.Register(app, people, forgejo, followed, working, given, cfg.URL, log)
	web.Register(app, people, forgejo, working, given, cfg.URL, cfg.ForgejoPublicURL, log)

	client := &http.Client{Timeout: 5 * time.Second}
	probes := health.Handler(map[string]health.Check{
		"database": pool.Ping,
		"forge":    forgeCheck(client, cfg.ForgejoURL),
	}, 3*time.Second, log)
	mux := http.NewServeMux()
	mux.Handle("/", http.MaxBytesHandler(api.Protect(app, web.ContentSecurityPolicy, log), 1<<20))
	mux.Handle("/git/", api.Protect(gateway.Handler(working, gateway.Usual, log), web.ContentSecurityPolicy, log)) // it has limits of its own
	mux.Handle("/healthz", probes)
	mux.Handle("/readyz", probes)
	return &giteond{mux, people, followed, working}, nil
}

func openDatabase(ctx context.Context, cfg config.Config) (*pgxpool.Pool, error) {
	// Set fields one by one rather than building a URL, so a password never needs escaping.
	pc, err := pgxpool.ParseConfig("sslmode=disable connect_timeout=5 pool_max_conns=10")
	if err != nil {
		return nil, err
	}
	port, err := net.LookupPort("tcp", cfg.DBPort)
	if err != nil {
		return nil, fmt.Errorf("GITEON_DB_PORT: %w", err)
	}
	pc.ConnConfig.Host = cfg.DBHost
	pc.ConnConfig.Port = uint16(port)
	pc.ConnConfig.Database = cfg.DBName
	pc.ConnConfig.User = cfg.DBUser
	pc.ConnConfig.Password = cfg.DBPassword
	pc.ConnConfig.RuntimeParams["application_name"] = "giteond"
	return pgxpool.NewWithConfig(ctx, pc)
}

func forgeCheck(client *http.Client, base *url.URL) health.Check {
	target := base.JoinPath("/api/healthz").String()
	return func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			return fmt.Errorf("forge health returned %s", res.Status)
		}
		return nil
	}
}

// healthcheck lets the container test itself; the image has no shell or curl.
func healthcheck() error {
	_, port, err := net.SplitHostPort(config.ListenAddress(os.Getenv))
	if err != nil {
		return fmt.Errorf("GITEON_LISTEN: %w", err)
	}
	client := &http.Client{Timeout: 3 * time.Second}
	res, err := client.Get("http://" + net.JoinHostPort("127.0.0.1", port) + "/healthz")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("health returned %s", res.Status)
	}
	return nil
}
