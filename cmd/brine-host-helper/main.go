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

const defaultConfig = "/etc/brine/host-helper.json"

// prune removes old records of settled runs. Only the owner runs it.
func prune(args []string, logger *log.Logger) {
	flags := flag.NewFlagSet("prune", flag.ExitOnError)
	config := flags.String("config", defaultConfig, "configuration file")
	olderThan := flags.String("older-than", "", "remove settled records older than this, such as 90d (required)")
	flags.Parse(args)
	if flags.NArg() != 0 {
		logger.Fatalf("unexpected argument %q", flags.Arg(0))
	}
	age, err := hosthelper.ParseAge(*olderThan)
	if err != nil {
		logger.Fatalf("--older-than: %v", err)
	}
	n, err := hosthelper.Prune(*config, age, logger)
	logger.Printf("removed %d records; kept %d recent, %d running or unknown, %d unreadable",
		n.Removed, n.Recent, n.Unsettled, n.Unreadable)
	if err != nil {
		logger.Fatal(err)
	}
	if n.Unreadable > 0 {
		os.Exit(1)
	}
}

func main() {
	logger := log.New(os.Stderr, "", 0)
	if len(os.Args) > 1 && os.Args[1] == "prune" {
		prune(os.Args[2:], logger)
		return
	}
	config := flag.String("config", defaultConfig, "configuration file")
	flag.Parse()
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
