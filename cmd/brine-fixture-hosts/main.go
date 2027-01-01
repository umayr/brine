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
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agent"
	"github.com/umayr/brine/internal/audit"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/brinetest"
	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/dill"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/git"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/httpx"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

const fixturePassword = "fixture-only-not-a-secret"

func main() {
	port := flag.String("port", "18260", "localhost port")
	containers := flag.Bool("containers", false, "pair hosts that serve synthetic containers, for the Containers page")
	history := flag.Bool("history", false, "add This machine and a metrics history seeded with synthetic samples")
	withRoutines := flag.Bool("routines", false, "with --containers, add stacks and routines for the Routines pages")
	withMoves := flag.Bool("moves", false, "pair hosts that stacks move between, for the page of a move")
	upgrading := flag.Bool("upgrades", false, "pair hosts whose agents are a release behind, for the pages of an upgrade")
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
	r := chi.NewRouter()
	r.Use(authn.Middleware)
	r.Use(audit.Throttle)
	r.Get("/login", authn.HandleLogin)
	r.Post("/login", authn.HandleLogin)
	r.Post("/logout", authn.HandleLogout)
	stacks, err := store.NewFSStore(dir)
	if err != nil {
		log.Fatal(err)
	}
	recipes, err := store.NewFSRecipeStore(dir)
	if err != nil {
		log.Fatal(err)
	}
	local := hosttest.NewEngine("local-engine")
	if *containers || *withMoves {
		local = hosttest.NewEngine("local-engine", localContainers()...)
		addInventory("local", local)
	} else if *history {
		local = busyContainers()
	}
	runner := dill.New()
	if runner.Variables, err = configvars.New(dir, stacks); err != nil {
		log.Fatal(err)
	}
	timeouts := httpx.Timeouts{Default: 30 * time.Second, Lifecycle: 30 * time.Second}
	pages := web.Deps{Agent: agent.NewLocalAgent(local, runner), Stacks: stacks, Recipes: recipes, Git: git.Open(dir), Auth: authn,
		RepositoryMoved: func(store.StackID) {}, DataDir: dir, Engine: "docker", Timeouts: timeouts, DeployTimeout: 30 * time.Second}
	var control *fixtureControl
	var stop func()
	if *containers {
		stop, control, err = fixtureContainers(&pages)
	} else if *withMoves {
		stop, err = fixtureMoves(&pages)
	} else if *upgrading {
		stop, err = fixtureUpgrades(&pages)
	} else {
		stop, err = fixtureHosts(&pages, *history)
	}
	if err != nil {
		log.Fatal(err)
	}
	defer stop()
	p := brinetest.Open(dir, stacks, pages.Git, pages.Deploys)
	pages.Audit, pages.Secrets, pages.RegistryLogins, pages.Destinations, pages.Repos = p.Audit, p.Secrets, p.RegistryLogins, p.Destinations, p.Repos
	pages.Catalogs, pages.Agents, pages.Groups, pages.Versions = p.Catalogs, p.Agents, p.Groups, p.Versions
	pages.Routines = p.Routines
	if pages.Moves == nil {
		pages.Moves = p.Moves
	}
	if *withRoutines {
		var alpha *hosttest.Engine
		if control != nil {
			alpha = control.engines["alpha"]
		}
		if err := fixtureRoutines(&pages, alpha, "http://127.0.0.1:"+*port); err != nil {
			log.Fatal(err)
		}
		// Without the routes, every page is the owner's.
		authn.SetRoutes(r)
		r.Get("/login/oidc", authn.HandleSSOStart)
		r.Get(audit.SignInPath, authn.HandleSSOCallback)
	}
	pages.Fleet = fleet.New(pages.Paired)
	handler, err := web.New(pages)
	p.Names.Names = handler
	if err != nil {
		log.Fatal(err)
	}
	handler.Mount(r)
	authn.SetPages(handler.Pages)

	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", *port))
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("synthetic hosts at http://%s (temporary data: %s)", listener.Addr(), dir)
	var root http.Handler = audit.Middleware(pages.Audit, r)(r)
	if control != nil {
		root = control.wrap(root)
	}
	server := &http.Server{Handler: root, ReadHeaderTimeout: 10 * time.Second}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	go func() { <-ctx.Done(); _ = server.Close() }()
	if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
		log.Print(err)
	}
}
