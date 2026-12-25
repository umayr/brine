package main

import (
	"fmt"
	"os"
	"time"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/deploys"
	"github.com/umayr/brine/internal/hosttest"
	"github.com/umayr/brine/internal/web"
)

const (
	gib       = uint64(1) << 30
	deploy    = agentapi.Access_ACCESS_DEPLOY
	readOnly  = agentapi.Access_ACCESS_READ_ONLY
	engDocker = agentapi.EngineKind_ENGINE_KIND_DOCKER
	engPodman = agentapi.EngineKind_ENGINE_KIND_PODMAN

	// The release that Brine and its agents run here, and the one before it.
	release, earlier = "v0.42.0", "v0.41.0"
)

func u32(v uint32) *uint32   { return &v }
func u64(v uint64) *uint64   { return &v }
func f64(v float64) *float64 { return &v }
func str(v string) *string   { return &v }
func disk(used float64, total uint64) *agentapi.DiskUsage {
	return &agentapi.DiskUsage{TotalBytes: total, AvailableBytes: uint64(float64(total) * (1 - used))}
}

func describe(os string, cpus uint32, mem uint64, kind agentapi.EngineKind, version, id string) *agentapi.DescribeResponse {
	d := &agentapi.DescribeResponse{
		AgentVersion: release, DillVersion: "0.25.0",
		Host: &agentapi.HostInfo{Hostname: "synthetic", OperatingSystem: os, Architecture: "amd64", CpuCount: u32(cpus), MemoryTotalBytes: u64(mem)},
	}
	if id != "" {
		d.Engine = &agentapi.EngineInfo{Kind: kind, Version: version, Id: id}
	}
	return d
}

// steady is a host that reports every reading, around the given levels.
func steady(seed float64, cpu, mem, diskUsed, load float64, memTotal, diskTotal uint64, engine func(n int) *string) func(n int) *agentapi.StreamHostMetricsResponse {
	return func(n int) *agentapi.StreamHostMetricsResponse {
		m := &agentapi.StreamHostMetricsResponse{
			MemoryTotalBytes:     u64(memTotal),
			MemoryAvailableBytes: u64(uint64(float64(memTotal) * (1 - hosttest.Wave(seed+1, mem, 0.03, n)))),
			LoadPerCore:          f64(hosttest.Wave(seed+3, load, 0.12, n)),
			EngineId:             engine(n),
		}
		if n > 0 {
			m.CpuUsedRatio = f64(hosttest.Wave(seed, cpu, 0.14, n))
		}
		if m.EngineId != nil {
			m.EngineDisk = disk(hosttest.Wave(seed+2, diskUsed, 0.004, n), diskTotal)
		}
		return m
	}
}

func always(id string) func(int) *string { return func(int) *string { return str(id) } }

// fixtureHosts pairs synthetic hosts through the real manager and in-process
// agents, for the Hosts pages. Nothing here reaches a real host.
func fixtureHosts(d *web.Deps, history bool) (func(), error) {
	root, err := os.MkdirTemp("", "brine-fixture-hosts-")
	if err != nil {
		return nil, err
	}
	lab, err := hosttest.NewLab(root)
	if err != nil {
		return nil, err
	}
	cleanup := func() { lab.Close(); _ = os.RemoveAll(root) }
	fail := func(err error) (func(), error) { cleanup(); return nil, err }

	// A host that was paired before Brine restarted and has not come back.
	spare, err := lab.Pair("spare", readOnly, &hosttest.Service{Description: describe("Debian 12", 2, 4*gib, engDocker, "27.3.1", "eng-spare")})
	if err != nil {
		return fail(err)
	}
	spare.Stop()
	if err := lab.Restart(); err != nil {
		return fail(err)
	}

	lab.Manager().SetBrineVersion(release)

	const backfill, step = 180, 5 * time.Second
	outdated := describe("Debian 13", 4, 8*gib, engDocker, "27.4.0", "eng-attic")
	outdated.AgentVersion = earlier
	hostsToPair := []struct {
		name   string
		access agentapi.Access
		svc    *hosttest.Service
		stop   bool
	}{
		{"node-b", deploy, &hosttest.Service{
			Description: describe("Ubuntu 24.04", 16, 64*gib, engDocker, "27.3.1", "eng-b"),
			Sample:      steady(1.1, 0.5, 0.83, 0.91, 0.4, 64*gib, 900*gib, always("eng-b")), Backfill: backfill, Step: step, Every: time.Second}, false},
		{"media", deploy, &hosttest.Service{
			Description: describe("Debian 13", 8, 32*gib, engDocker, "27.4.0", "eng-media"),
			Sample:      steady(2.2, 0.22, 0.61, 0.72, 0.18, 32*gib, 500*gib, always("eng-media")), Backfill: backfill, Step: step, Every: time.Second}, false},
		{"nas", readOnly, &hosttest.Service{
			Description: describe("TrueNAS 25.04", 4, 16*gib, engDocker, "26.1.5", "eng-nas"),
			Sample:      steady(6.6, 0.12, 0.35, 0.6, 0.1, 16*gib, 800*gib, always("eng-nas")), Every: time.Second}, false},
		{"lab-1", readOnly, &hosttest.Service{
			Description: describe("Alpine 3.21", 4, 8*gib, engDocker, "", ""),
			Sample:      steady(3.3, 0.3, 0.4, 0.5, 0.2, 8*gib, 100*gib, func(int) *string { return nil }), Backfill: 60, Step: step, Every: time.Second}, false},
		{"build", deploy, &hosttest.Service{
			Description: describe("Fedora 42", 12, 32*gib, engPodman, "5.3.1", "eng-build-1"),
			Sample: steady(4.4, 0.4, 0.5, 0.35, 0.3, 32*gib, 400*gib, func(n int) *string {
				if n >= 190 {
					return str("eng-build-2")
				}
				return str("eng-build-1")
			}), Backfill: backfill, Step: step, Every: time.Second}, false},
		{"flaky", readOnly, &hosttest.Service{
			Description: describe("Debian 12", 4, 8*gib, engDocker, "27.3.1", "eng-flaky"),
			Sample:      steady(5.5, 0.18, 0.44, 0.3, 0.1, 8*gib, 120*gib, always("eng-flaky")), Backfill: 90, Step: step, Every: time.Second, StallAfter: 3}, false},
		// The one the revoke test removes.
		{"disposable", readOnly, &hosttest.Service{
			Description: describe("Debian 12", 2, 4*gib, engDocker, "27.3.1", "eng-disposable")}, false},
		// Paired and seen, then gone: shows what it last reported.
		{"node-c", deploy, &hosttest.Service{
			Description: describe("Fedora 42", 4, 8*gib, engPodman, "5.3.0", "eng-c")}, true},
		// Not upgraded with Brine yet, so it is refused.
		{"attic", deploy, &hosttest.Service{Description: outdated}, false},
	}
	for _, h := range hostsToPair {
		// Each lists its containers, none here: a host that cannot is shown as not read.
		h.svc.Engine = hosttest.NewEngine("eng-" + h.name)
		agent, err := lab.Pair(h.name, h.access, h.svc)
		if err != nil {
			return fail(fmt.Errorf("pair %s: %w", h.name, err))
		}
		if h.stop {
			agent.Stop()
		}
	}
	for _, h := range lab.Manager().List() {
		if h.Name != "attic" {
			continue
		}
		for _, stack := range []string{"photos", "recipes"} {
			if _, err := d.Stacks.Create(stack, "// synthetic\n"); err != nil {
				return fail(err)
			}
			if err := d.Stacks.SetHost(stack, h.ID); err != nil {
				return fail(err)
			}
		}
	}
	d.Paired, d.Pairing = lab.Manager(), lab.Manager()
	if history {
		stop, err := fixtureHistory(d, root, lab)
		if err != nil {
			return fail(err)
		}
		return func() { stop(); cleanup() }, nil
	}
	if err := fixtureDeploys(d, &deploys.Hosts{Paired: lab.Manager()}, root); err != nil {
		return fail(err)
	}
	return cleanup, nil
}
