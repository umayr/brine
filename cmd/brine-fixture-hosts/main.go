// Command brine-fixture-hosts serves the Hosts pages over synthetic hosts for
// browser tests and screenshots. The hosts are real manager connections to agents
// that run in this process and report invented readings; nothing reaches a real
// host or engine. Sign in as admin with the fixture password.
package main

import (
	"context"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/web"
)

const fixturePassword = "fixture-only-not-a-secret"

func main() {
	port := flag.String("port", "18260", "localhost port")
	flag.Parse()

	dir, err := os.MkdirTemp("", "brine-fixture-hosts-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)

	authn, err := auth.New(auth.Config{User: "admin", Password: fixturePassword, APIToken: "fixture-only-api-token"})
	if err != nil {
		log.Fatal(err)
	}
	auditLog := audit.Open(filepath.Join(dir, "audit"), audit.DefaultMaxBytes)
	r := chi.NewRouter()
	r.Use(authn.Middleware)
	r.Get("/login", authn.HandleLogin)
	r.Post("/login", authn.HandleLogin)
	r.Post("/logout", authn.HandleLogout)
	handler := web.New(nil, nil, nil, nil, "docker", false, authn, 30*time.Second)
	handler.EnableAudit(auditLog)
	web.Mount(r, handler, httpx.Timeouts{Default: 30 * time.Second, Lifecycle: 30 * time.Second})
	stop, err := enableFixtureHosts(handler)
	if err != nil {
		log.Fatal(err)
	}
	defer stop()

	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", *port))
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("synthetic hosts at http://%s (temporary data: %s)", listener.Addr(), dir)
	server := &http.Server{Handler: audit.Middleware(auditLog, r)(r), ReadHeaderTimeout: 10 * time.Second}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() { <-ctx.Done(); _ = server.Close() }()
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Print(err)
	}
}
