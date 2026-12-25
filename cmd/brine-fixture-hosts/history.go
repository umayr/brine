package main

import (
	"log"
	"path/filepath"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hostdeploy"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/metricshistory"
	"github.com/umayr/brine/internal/moves"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/web"
)

// enableDeploys lets handler deploy stacks to hosts, whose moves hold them.
func enableDeploys(handler *web.Handler, stacks store.StackStore, hosts *deploys.Hosts, root string, moving *moves.Service) error {
	requests := hostdeploy.New(hosts, hostdeploy.NewStore(filepath.Join(root, "host-deploys")), nil)
	if moving != nil {
		requests.Moving, requests.Moved = moving.Held, moving.Arrived
	}
	service, err := deploys.New(deploys.Deps{Stacks: stacks, Requests: requests, Hosts: hosts, Timeout: 30 * time.Second})
	if err == nil {
		handler.EnableDeploys(service)
	}
	return err
}

// enableFixtureHistory turns on This machine, served by an in-process
// synthetic agent, and a metrics history seeded with synthetic samples for it
// and for the paired host "media": the last 7 days at one a minute, with
// nothing recorded from 20 to 35 minutes ago and from 30 to 36 hours ago.
// Nothing is sampled for real.
func enableFixtureHistory(handler *web.Handler, root string, lab *hosttest.Lab) (func(), error) {
	own, err := agentlink.ServeLocal(&hosttest.Service{
		Description: describe("Debian 13", 6, 24*gib, engDocker, "28.0.1", "eng-own", true),
		Sample:      steady(6.6, 0.35, 0.55, 0.47, 0.25, 24*gib, 250*gib, always("eng-own")), Backfill: 180, Step: 5 * time.Second, Every: time.Second,
	}, func() agentapi.Access { return deploy }, log.Printf)
	if err != nil {
		return nil, err
	}
	stacks, err := store.NewFSStore(root)
	if err == nil {
		err = enableDeploys(handler, stacks, &deploys.Hosts{Local: own.Client(), Paired: lab.Manager()}, root, nil)
	}
	if err != nil {
		own.Close()
		return nil, err
	}

	store, err := metricshistory.Open(filepath.Join(root, metricshistory.FileName), 0)
	if err != nil {
		own.Close()
		return nil, err
	}
	media := ""
	for _, h := range lab.Manager().List() {
		if h.Name == "media" {
			media = h.ID
		}
	}
	now := time.Now()
	// A few samples from over a year ago, for the Clear History check: the
	// charts read only the last 7 days, so these are seen only by a clear.
	old := now.AddDate(-1, -1, 0)
	for n := range 3 {
		v := 0.5
		for _, host := range []string{hostdeploy.LocalHost, media} {
			store.Record(host, metricshistory.Sample{At: old.Add(time.Duration(n) * time.Minute), CPU: &v})
		}
	}
	// One transaction a host: a row each takes minutes on a slow disk.
	week := map[string][]metricshistory.Sample{}
	for i := 7 * 24 * 60; i > 0; i-- {
		at := now.Add(-time.Duration(i) * time.Minute)
		ago := now.Sub(at)
		if ago > 20*time.Minute && ago < 35*time.Minute || ago > 30*time.Hour && ago < 36*time.Hour {
			continue
		}
		for n, host := range []string{hostdeploy.LocalHost, media} {
			wave := func(seed, base, spread float64) *float64 {
				v := hosttest.Wave(seed+float64(n), base, spread, i/7)
				return &v
			}
			memTotal, diskTotal := uint64(24*gib), uint64(250*gib)
			memAvail := uint64(float64(memTotal) * (1 - *wave(1, 0.55, 0.05)))
			diskAvail := uint64(float64(diskTotal) * (1 - *wave(2, 0.47, 0.01)))
			week[host] = append(week[host], metricshistory.Sample{At: at, CPU: wave(0, 0.35, 0.2), Load: wave(3, 0.25, 0.15),
				MemoryTotal: &memTotal, MemoryAvailable: &memAvail, DiskTotal: &diskTotal, DiskAvailable: &diskAvail})
		}
	}
	for host, samples := range week {
		store.Record(host, samples...)
	}
	handler.SetMetricsHistory(store)
	return func() { store.Close(); own.Close() }, nil
}
