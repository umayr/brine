//go:build integration

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestSQLiteOnlineBackupIsolatedRestore(t *testing.T) {
	env := integrationEnv(t)
	root := repoRoot(t)
	bin := dillBinary(t, root)
	id := fmt.Sprintf("%s-%d", env.engine, time.Now().UnixNano())
	sourceStack, destStack := "dillsql-src-"+id, "dillsql-dst-"+id
	sourceVol, backupVol, destVol := "dillsql-src-"+id, "dillsql-backup-"+id, "dillsql-dst-"+id
	sourceCfg, destCfg := filepath.Join(t.TempDir(), "source.pkl"), filepath.Join(t.TempDir(), "dest.pkl")
	writeSQLiteConfig(t, sourceCfg, root, env.engine, sourceStack, sourceVol)
	writeSQLiteConfig(t, destCfg, root, env.engine, destStack, destVol)
	for _, vol := range []string{sourceVol, backupVol, destVol} {
		if volumeExists(t, env.engine, vol) {
			t.Fatalf("fixture volume already exists: %s", vol)
		}
		runEngine(t, env.engine, "volume", "create", vol)
		t.Cleanup(func() {
			if volumeExists(t, env.engine, vol) {
				runEngine(t, env.engine, "volume", "rm", vol)
			}
		})
	}
	// Cleanup runs in reverse registration order: detach stacks before removing volumes.
	cleanupStack(t, bin, sourceCfg, sourceStack)
	cleanupStack(t, bin, destCfg, destStack)
	runDill(t, true, bin, "-f", sourceCfg, "--timeout", testTimeout(), "up")
	waitSQLiteReady(t, bin, sourceCfg)
	assertMount(t, env.engine, sourceStack+"_app", sourceVol)
	baseline := "baseline-" + id
	sourceCode := fmt.Sprintf("import sqlite3; d=sqlite3.connect('/data/catalog.sqlite'); d.execute('create table records(value text primary key)'); d.execute('insert into records values (?)', (%q,)); d.commit()", baseline)
	runDill(t, true, bin, "-f", sourceCfg, "exec", "app", "python3", "-c", sourceCode)
	backupCode := "import sqlite3; s=sqlite3.connect('file:/data/catalog.sqlite?mode=ro', uri=True); d=sqlite3.connect('/backup/catalog.sqlite'); s.backup(d); d.close(); s.close()"
	runEngine(t, env.engine, "run", "--rm", "--volumes-from", sourceStack+"_app", "-v", backupVol+":/backup", "docker.io/library/python:3.12-alpine", "python3", "-c", backupCode)
	post := "post-backup-" + id
	runDill(t, true, bin, "-f", sourceCfg, "exec", "app", "python3", "-c", fmt.Sprintf("import sqlite3; d=sqlite3.connect('/data/catalog.sqlite'); d.execute('insert into records values (?)', (%q,)); d.commit()", post))
	// Start the destination first and validate its actual mount before restoration writes.
	runDill(t, true, bin, "-f", destCfg, "--timeout", testTimeout(), "up")
	waitSQLiteReady(t, bin, destCfg)
	assertMount(t, env.engine, destStack+"_app", destVol)
	runEngine(t, env.engine, "run", "--rm", "-v", backupVol+":/backup:ro", "-v", destVol+":/data", "docker.io/library/python:3.12-alpine", "python3", "-c", "import shutil; shutil.copyfile('/backup/catalog.sqlite', '/data/catalog.sqlite')")
	assertSQLiteRows(t, bin, destCfg, []string{baseline})
	destMarker := "dest-only-" + id
	runDill(t, true, bin, "-f", destCfg, "exec", "app", "python3", "-c", fmt.Sprintf("import sqlite3; d=sqlite3.connect('/data/catalog.sqlite'); d.execute('insert into records values (?)', (%q,)); d.commit()", destMarker))
	assertSQLiteRows(t, bin, sourceCfg, []string{baseline, post})
	assertSQLiteRows(t, bin, destCfg, []string{baseline, destMarker})
}

func writeSQLiteConfig(t *testing.T, path, root, engine, stack, volume string) {
	t.Helper()
	body := fmt.Sprintf(`amends %q
config {
 name = %q; engine = %q
 volumes { ["database"] { ownership = "external"; name = %q } }
 services { ["app"] { image = "docker.io/library/python:3.12-alpine"; command = List("python3", "-c", "import time; time.sleep(3600)"); mounts { new VolumeMount { volume = "database"; target = "/data" } } } }
}`, filepath.ToSlash(filepath.Join(root, "dill.pkl")), stack, engine, volume)
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func waitSQLiteReady(t *testing.T, bin, cfg string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		cmd := exec.CommandContext(ctx, bin, "-f", cfg, "exec", "app", "python3", "-c", "import sqlite3; sqlite3.connect('/data/catalog.sqlite').execute('select 1')")
		err := cmd.Run()
		cancel()
		if err == nil {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
	t.Fatal("SQLite app did not become ready within 30 seconds")
}

func assertSQLiteRows(t *testing.T, bin, cfg string, want []string) {
	t.Helper()
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	code := fmt.Sprintf("import json,sqlite3; d=sqlite3.connect('/data/catalog.sqlite'); assert d.execute('pragma integrity_check').fetchone()==('ok',); assert sorted(r[0] for r in d.execute('select value from records'))==sorted(json.loads(%q))", string(encoded))
	runDill(t, true, bin, "-f", cfg, "exec", "app", "python3", "-c", code)
}

func assertMount(t *testing.T, engine, container, volume string) {
	t.Helper()
	out := runEngine(t, engine, "inspect", container)
	var details []struct {
		Mounts []struct {
			Name        string `json:"Name"`
			Destination string `json:"Destination"`
		} `json:"Mounts"`
	}
	if err := json.Unmarshal([]byte(out), &details); err != nil {
		t.Fatal(err)
	}
	if len(details) != 1 {
		t.Fatalf("inspect returned %d containers", len(details))
	}
	for _, m := range details[0].Mounts {
		if m.Name == volume && m.Destination == "/data" {
			return
		}
	}
	t.Fatalf("container %s lacks volume %s at /data", container, volume)
}
