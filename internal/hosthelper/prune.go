//go:build linux || darwin

package hosthelper

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Pruned counts what Prune did with the records.
type Pruned struct {
	Removed    int
	Recent     int // settled, but not old enough
	Unsettled  int // running or unknown
	Unreadable int
}

// ParseAge reads an age such as "90d" or "36h".
func ParseAge(s string) (time.Duration, error) {
	var age time.Duration
	var err error
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n uint64
		n, err = strconv.ParseUint(days, 10, 16)
		age = time.Duration(n) * 24 * time.Hour
	} else {
		age, err = time.ParseDuration(s)
	}
	if err != nil || age <= 0 {
		return 0, fmt.Errorf("%q is not an age such as 90d or 36h", s)
	}
	return age, nil
}

// Prune removes the records of settled runs that were last written more than
// age ago. Records of running and unknown runs, and ones it cannot read, stay.
// It is safe while the helper runs, because the helper never writes a settled
// record again. The caller must be the user that owns the state folder.
func Prune(configPath string, age time.Duration, logger *log.Logger) (Pruned, error) {
	return prune(configPath, "/", age, logger)
}

func prune(configPath, trust string, age time.Duration, logger *log.Logger) (n Pruned, err error) {
	if age <= 0 {
		return n, errors.New("the age must be positive")
	}
	cfg, err := loadConfig(configPath, trust)
	if err != nil {
		return n, err
	}
	runs := filepath.Join(cfg.StateDir, "runs")
	for _, dir := range []string{cfg.StateDir, runs} {
		if err := checkPath(dir, trust, true); err != nil {
			return n, fmt.Errorf("state_dir: %w", err)
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return n, err
		}
		if st, ok := info.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != os.Geteuid() {
			return n, fmt.Errorf("%s belongs to another user; run prune as the helper's user", dir)
		}
	}
	entries, err := os.ReadDir(runs)
	if err != nil {
		return n, err
	}
	cutoff := time.Now().Add(-age)
	for _, e := range entries {
		// Other names are records the helper is still writing.
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		path := filepath.Join(runs, e.Name())
		info, err := os.Lstat(path)
		var rec record
		if err == nil {
			rec, err = readRecord(path, id)
		}
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			switch rec.State {
			case Running, Unknown:
				n.Unsettled++
				continue
			case Succeeded, Failed, Stopped, NotStarted:
			default:
				err = fmt.Errorf("unrecognised state %q", rec.State)
			}
		}
		if err != nil {
			n.Unreadable++
			logger.Printf("run %s: kept, the record cannot be read: %v", id, err)
			continue
		}
		if !info.ModTime().Before(cutoff) {
			n.Recent++
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return n, err
		}
		n.Removed++
	}
	return n, syncDir(runs)
}
