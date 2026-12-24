package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"minirail/internal/apps"
	"minirail/internal/build"
	"minirail/internal/caddy"
	"minirail/internal/docker"
	"minirail/internal/pg"
	"minirail/internal/storage"
	"minirail/internal/web"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	config, err := apps.LoadConfig(os.Getenv)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Initialize storage
	store, err := storage.NewFileStore(config.DataDir)
	if err != nil {
		return err
	}

	// Initialize Docker CLI manager
	usePublishedPorts := os.Getenv("USE_PUBLISHED_PORTS") == "true"
	dockerCLI, err := docker.NewCLI(
		config.Registry,
		config.RegistryUser,
		config.RegistryPass,
		config.PGAdminURL,
		usePublishedPorts,
	)
	if err != nil {
		return err
	}
	dockerCLI.CPULimit = os.Getenv("APP_CPU_LIMIT")
	dockerCLI.MemoryLimit = os.Getenv("APP_MEMORY_LIMIT")
	if err := docker.ValidateMemoryLimit(dockerCLI.MemoryLimit); err != nil {
		return err
	}

	// Initialize Caddy client
	caddyClient := caddy.NewClient(config.CaddyAdminURL)
	caddyClient.HSTS, err = caddy.ParseHSTSSetting(os.Getenv("APP_HSTS"))
	if err != nil {
		return err
	}

	// Check Caddy health
	if err := caddyClient.Health(ctx); err != nil {
		log.Printf("Warning: Caddy health check failed: %v", err)
	}

	// Initialize builder
	buildDir := os.Getenv("BUILD_DIR")
	if buildDir == "" {
		buildDir = "/var/lib/minirail/builds"
	}
	builder, err := build.NewBuilder(
		config.GitHubToken,
		config.Registry,
		config.RegistryUser,
		config.RegistryPass,
		buildDir,
	)
	if err != nil {
		return err
	}

	// Initialize web server
	server := &web.Server{
		Config:      config,
		Store:       store,
		Builder:     builder,
		DockerCLI:   dockerCLI,
		CaddyClient: caddyClient,
		HSTS:        caddyClient.HSTS,
	}

	if config.PGAdminURL != "" {
		server.Provision = pg.Provisioner{AdminURL: config.PGAdminURL}.Provision
	}

	if err := server.RestoreRoutes(ctx); err != nil {
		log.Printf("Warning: Caddy routes were not restored: %v", err)
	}

	// Start HTTP server
	httpServer := &http.Server{
		Addr:              config.Addr,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("minirail listening on %s", config.Addr)
	log.Printf("Domain: %s", config.Domain)
	log.Printf("Registry: %s", config.Registry)

	if err := httpServer.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	log.Printf("Shutting down after the running container restarts")
	server.FinishRestarts()
	return nil
}
