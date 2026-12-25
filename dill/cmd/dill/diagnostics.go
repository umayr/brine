package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
	"github.com/umayr/brine/dill/internal/plan"
)

type diagLog struct {
	buf       bytes.Buffer
	truncated bool
}

func (b *diagLog) Write(p []byte) (int, error) {
	room := (256 << 10) - b.buf.Len()
	if len(p) > room {
		b.buf.Write(p[:room])
		b.truncated = true
		return room, io.ErrShortWrite
	}
	return b.buf.Write(p)
}

// diagReport is report.json in the bundle.
type diagReport struct {
	Format        int            `json:"format"`
	Dill          string         `json:"dill"`
	Engine        string         `json:"engine"`
	EngineVersion string         `json:"engineVersion"`
	Plan          map[string]int `json:"plannedChanges,omitempty"`
	SecretFiles   string         `json:"secretFiles,omitempty"`
	Operation     string         `json:"operation"`
	Services      []diagService  `json:"services"`
}

type diagService struct {
	Name      string `json:"service"`
	State     string `json:"state"`
	Log       string `json:"log,omitempty"`
	Partial   bool   `json:"partial,omitempty"`
	Readiness string `json:"readiness,omitempty"`
}

func runDiagnostics(ctx context.Context, opts commandOptions, args []string) error {
	fs := flag.NewFlagSet("diagnostics", flag.ContinueOnError)
	addConfigFlags(fs, &opts)
	out := fs.String("output", "", "new private .tar.gz path")
	selected := map[string]bool{}
	fs.Func("include-logs", "include bounded raw application logs for this service (repeatable)", func(v string) error { selected[v] = true; return nil })
	since := fs.Duration("since", 15*time.Minute, "maximum log lookback")
	if err := fs.Parse(args); err != nil {
		return usageError{err.Error()}
	}
	if fs.NArg() != 0 || *out == "" || len(selected) > 8 || *since <= 0 || *since > 24*time.Hour {
		return usageError{"expected --output PATH and at most 8 log selections, lookback <=24h"}
	}
	if opts.secretMode() {
		return config.ErrSecretUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cfg, err := loadConfig(ctx, opts)
	if err != nil {
		// The message stays fixed so it cannot leak configuration content.
		unavailable := errors.New("diagnostics configuration unavailable")
		if failureKind(err) == "invalid_input" {
			return &config.InvalidError{Err: unavailable}
		}
		return unavailable
	}
	if len(cfg.Services) > 512 {
		return errors.New("too many services")
	}
	for n := range selected {
		if cfg.Services[n] == nil {
			return usageError{"unknown log selection"}
		}
	}
	stack := resolveStackNameWithOptions(cfg, opts)
	e, err := openEngine(ctx, cfg, opts)
	available := err == nil && e != nil
	if available {
		defer e.Close()
	}
	f, err := os.CreateTemp(filepath.Dir(*out), ".dill-diag-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	add := func(name string, b []byte) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(b))}); err != nil {
			return err
		}
		_, err := tw.Write(b)
		return err
	}
	report := diagReport{Format: 1, Dill: version, Engine: "unavailable", EngineVersion: "unknown", Operation: "not collected"}
	if available {
		describeEngine(ctx, &report, e, opts, cfg, stack)
	}
	for i, n := range slices.Sorted(maps.Keys(cfg.Services)) {
		r := diagService{Name: n, State: "unknown"}
		id := ""
		if available {
			id = describeService(ctx, &r, e, cfg.Services[n], stack)
		}
		if id != "" && selected[n] {
			var b diagLog
			err := e.Logs(ctx, id, orchestrator.LogOptions{Tail: 200, Since: since.String(), Timestamps: true}, &b)
			r.Partial = b.truncated || err != nil
			r.Log = fmt.Sprintf("logs/%03d.log", i)
			if err := add(r.Log, b.buf.Bytes()); err != nil {
				return err
			}
		}
		report.Services = append(report.Services, r)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := add("report.json", data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if err := gz.Close(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Link(f.Name(), *out)
}

// describeEngine adds what the engine is and how many changes of each kind up
// would make.
func describeEngine(ctx context.Context, report *diagReport, e orchestrator.Engine, opts commandOptions, cfg *config.DillConfig, stack string) {
	report.Engine = e.EngineName()
	if ver := e.DiagnosticVersion(ctx); regexp.MustCompile(`^[0-9][0-9A-Za-z.+_-]{0,63}$`).MatchString(ver) {
		report.EngineVersion = ver
	}
	if err := resolveSecretFiles(opts, cfg); err != nil {
		report.SecretFiles = err.Error() // names what is missing, never a value
		return
	}
	p, err := plan.Compute(ctx, cfg, e, stack)
	if err != nil {
		return
	}
	report.Plan = map[string]int{}
	for _, ch := range p.Changes {
		key, _ := ch.Kind.MarshalJSON()
		report.Plan[string(key[1:len(key)-1])]++
	}
}

// describeService fills in r from the service's container. What cannot be read
// stays unknown. It returns the container's ID if its log may be read.
func describeService(ctx context.Context, r *diagService, e orchestrator.Engine, svc *config.Service, stack string) (id string) {
	name := svc.EffectiveContainerName(stack, r.Name)
	live, err := e.InspectConfig(ctx, name)
	if errors.Is(err, orchestrator.ErrNotFound) {
		r.State = "absent"
		return ""
	}
	if err != nil || live == nil || live.ID == "" || orchestrator.CheckOwnership(name, stack, r.Name, live) != nil {
		return ""
	}
	if _, protected := live.SystemLabels[orchestrator.SecretEnabledLabel]; protected {
		r.State = "protected"
		return ""
	}
	if st, err := e.ServiceStatus(ctx, live.ID); err == nil && st != nil {
		switch st.State {
		case "running", "exited", "paused", "created", "restarting", "stopped", "dead":
			r.State = st.State
		}
	}
	if r.State == "running" && svc.HasHealthCheck() {
		switch ready, err := e.IsReady(ctx, live.ID, true); {
		case err != nil:
			r.Readiness = "unknown"
		case ready:
			r.Readiness = "ready"
		default:
			r.Readiness = "not ready"
		}
	}
	return live.ID
}
