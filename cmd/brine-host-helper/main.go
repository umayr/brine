//go:build linux || darwin

// Command brine-host-helper runs the scripts a host's owner has listed, for a
// Brine agent on that host. See docs/host-helper.md.
package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/umayr/brine/internal/hosthelper"
)

func main() {
	config := flag.String("config", "/etc/brine/host-helper.json", "configuration file")
	flag.Parse()
	logger := log.New(os.Stderr, "", 0)
	if flag.NArg() != 0 {
		logger.Fatalf("unexpected argument %q", flag.Arg(0))
	}
	server, err := hosthelper.Open(*config, logger)
	if err != nil {
		logger.Fatal(err)
	}
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)
	served := make(chan error, 1)
	go func() { served <- server.Serve() }()
	select {
	case err := <-served:
		logger.Fatal(err)
	case <-signals:
	}
	// Wait for running scripts; a second signal stops them.
	logger.Print("stopping; waiting for running scripts")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-signals; cancel() }()
	server.Close(ctx)
}
