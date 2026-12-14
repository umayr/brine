package agentclient

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

// Explicit opt-in: this mutates ONLY the disposable daemon supplied by the caller.
func TestHTTPSRealManagedLifecycle(t *testing.T) {
	if os.Getenv("DILL_AGENT_REAL_LIFECYCLE") != "1" {
		t.Skip("requires explicit disposable Linux runtime qualification")
	}
	if runtime.GOOS != "linux" {
		t.Fatal("native Linux required")
	}
	bin, pkl, schema, socket := os.Getenv("DILL_AGENT_HTTPS_BIN"), os.Getenv("DILL_PKL_PATH"), os.Getenv("BRINE_TEST_DILL_SCHEMA"), os.Getenv("DILL_QUAL_SOCKET")
	if bin == "" || pkl == "" || schema == "" || socket == "" {
		t.Fatal("explicit binary, Pkl, schema and disposable socket required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	engine := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}, Timeout: 10 * time.Second}
	defer engine.CloseIdleConnections()
	engineCall := func(method, path string) []byte {
		t.Helper()
		r, _ := http.NewRequestWithContext(ctx, method, "http://docker"+path, nil)
		resp, e := engine.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode >= 300 {
			t.Fatalf("engine %s %s: %d %s", method, path, resp.StatusCode, b)
		}
		return b
	}
	var info struct{ ID string }
	if json.Unmarshal(engineCall("GET", "/info"), &info) != nil || info.ID == "" {
		t.Fatal("daemon identity unavailable")
	}
	stack := fmt.Sprintf("brine-it-lifecycle-%d", time.Now().UnixNano())
	dir := t.TempDir()
	os.Chmod(dir, 0700)
	credentials := filepath.Join(dir, "credentials")
	command := func(args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, bin, append([]string{"agent"}, args...)...)
	}
	if out, e := command("init-https", "--dir", credentials).CombinedOutput(); e != nil {
		t.Fatalf("init: %v %s", e, out)
	}
	newToken := func() string {
		t.Helper()
		b := make([]byte, 32)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	token := newToken()
	tokenFile := filepath.Join(dir, "deployment-token")
	os.WriteFile(tokenFile, []byte(token), 0600)
	for _, name := range []string{"stages", "catalog", "coordination", "history"} {
		os.Mkdir(filepath.Join(dir, name), 0700)
	}
	reserve, _ := net.Listen("tcp", "127.0.0.1:0")
	address := reserve.Addr().String()
	args := []string{"--https-listen", address, "--https-dir", credentials, "--engine-socket", socket, "--engine-id", "11111111-1111-4111-8111-111111111111", "--generation", "1", "--daemon-id", info.ID, "--https-deploy-token-file", tokenFile, "--https-staging-root", filepath.Join(dir, "stages"), "--https-staging-catalog", filepath.Join(dir, "catalog"), "--https-preview-state", filepath.Join(dir, "coordination"), "--https-preview-pkl", pkl, "--https-apply-state", filepath.Join(dir, "history")}
	for _, grant := range []string{"stage", "manifest", "preview", "journal", "journal-apply", "start-preview", "start", "stop-preview", "stop", "restart-preview", "restart", "status", "fence"} {
		args = append(args, "--https-deploy-grant", grant)
	}
	raw, e := command(append(args, "--print-https-pairing")...).Output()
	if e != nil {
		reserve.Close()
		t.Fatal("pair export", e)
	}
	pair, e := ParsePairing(raw)
	if e != nil {
		t.Fatal(e)
	}
	reserve.Close()
	var process *exec.Cmd
	startAgent := func() {
		t.Helper()
		process = command(args...)
		if err := process.Start(); err != nil {
			t.Fatal(err)
		}
	}
	stopAgent := func() {
		if process != nil {
			_ = process.Process.Kill()
			_ = process.Wait()
			process = nil
		}
	}
	startAgent()
	defer stopAgent()
	var c *Client
	var epoch string
	for ctx.Err() == nil {
		c, epoch, e = pair.OpenDeploymentCurrent(ctx, ctx, address, token, func(context.Context) bool { return true })
		if e == nil {
			break
		}
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Millisecond):
		}
	}
	if e != nil {
		t.Fatal("open agent", e)
	}
	defer c.Close()
	schemaBytes, e := os.ReadFile(schema)
	if e != nil {
		t.Fatal(e)
	}
	compose := []byte(fmt.Sprintf(`amends "dill.pkl"
config {
 name = %q
 engine = "docker"
 services {
  ["app"] {
   image = "docker.io/library/busybox:1.36"
   command = List("sh", "-c", "trap 'sleep 3; exit 0' TERM; while true; do sleep 1; done")
  }
 }
}
`, stack))
	files := []map[string]any{}
	for name, content := range map[string][]byte{"compose.pkl": compose, "dill.pkl": schemaBytes} {
		files = append(files, map[string]any{"path": name, "bytes": base64.StdEncoding.EncodeToString(content), "length": len(content), "sha256": fmt.Sprintf("%x", sha256.Sum256(content))})
	}
	body, _ := json.Marshal(map[string]any{"schema": "dill.snapshot.v1", "entrypoint": "compose.pkl", "files": files})
	stage, e := c.Stage(ctx, epoch, body)
	if e != nil {
		t.Fatal("stage", e)
	}
	manifest, e := c.Snapshot(ctx, epoch, stage)
	if e != nil {
		t.Fatal(e)
	}
	digest := fmt.Sprintf("%x", manifest.Digest())
	preview, e := c.PreviewDeployment(ctx, epoch, stage, digest, stack)
	if e != nil {
		t.Fatal("create preview", e)
	}
	if !preview.CreateEnabled || preview.JournalID == "" || preview.SelectionDigest == nil {
		t.Fatal("unqualified creation preview")
	}
	discovered, err := c.DeploymentJournal(ctx, epoch)
	if err != nil || discovered != preview.JournalID {
		t.Fatal("separately granted current journal discovery", err)
	}
	id := fmt.Sprintf("%032x", 1)
	cleanupPinned := false
	defer func() {
		if !cleanupPinned {
			// A missing reply or incomplete inventory is not cleanup authority.
			t.Errorf("fixture creation or cleanup unconfirmed; inspect disposable stack %q, journal %s, create request %s before retrying", stack, preview.JournalID, id)
		}
	}()
	result, e := c.ApplyJournalDeployment(ctx, epoch, stage, digest, stack, *preview.SelectionDigest, id, "create", preview.JournalID)
	if e != nil || result.State != "succeeded" {
		t.Fatal("create", e, result)
	}
	var containers []struct {
		ID     string `json:"Id"`
		Labels map[string]string
	}
	if json.Unmarshal(engineCall("GET", "/containers/json?all=1"), &containers) != nil {
		t.Fatal("fixture inventory")
	}
	createdIDs := []string{}
	for _, item := range containers {
		if item.Labels["dill.stack"] == stack && item.Labels["dill.managed"] == "true" {
			createdIDs = append(createdIDs, item.ID)
		}
	}
	var network struct {
		ID   string `json:"Id"`
		Name string
	}
	if json.Unmarshal(engineCall("GET", "/networks/"+stack), &network) != nil || network.Name != stack || network.ID == "" || len(createdIDs) != 1 {
		t.Fatal("fixture identities unavailable")
	}
	// Clean up only the captured immutable IDs. An object with the same
	// stack/network name is not this test's cleanup authority.
	cleanupPinned = true
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		for _, path := range append([]string{"/containers/" + createdIDs[0] + "?force=1"}, "/networks/"+network.ID) {
			req, _ := http.NewRequestWithContext(cleanup, "DELETE", "http://docker"+path, nil)
			resp, err := engine.Do(req)
			if err != nil {
				t.Errorf("fixture cleanup %s: %v", path, err)
				continue
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode >= 300 {
				t.Errorf("fixture cleanup %s HTTP%d", path, resp.StatusCode)
			}
		}
	}()
	inspect := func() (bool, string) {
		t.Helper()
		var item struct {
			ID    string `json:"Id"`
			State struct {
				Running   bool
				StartedAt string
			}
		}
		if json.Unmarshal(engineCall("GET", "/containers/"+createdIDs[0]+"/json"), &item) != nil || item.ID != createdIDs[0] || item.State.StartedAt == "" {
			t.Fatal("fixture inspection unavailable")
		}
		return item.State.Running, item.State.StartedAt
	}
	_, started := inspect()
	// Monitor pairing alone must not acquire execution authority on the wire.
	monitor, _, err := pair.Open(ctx, ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(ctx, "POST", monitor.baseURL+"/v1/deploy/stop-preview", bytes.NewBufferString(fmt.Sprintf(`{"stack":%q}`, stack)))
	req.Header.Set("Authorization", "Bearer "+pair.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(journalHeader, preview.JournalID)
	denied, err := monitor.http.Do(req)
	if err != nil {
		monitor.Close()
		t.Fatal(err)
	}
	io.Copy(io.Discard, denied.Body)
	denied.Body.Close()
	monitor.Close()
	if denied.StatusCode != http.StatusForbidden {
		t.Fatal("monitor gained lifecycle authority")
	}
	for i, action := range []string{"stop", "stop", "start", "restart"} {
		p, e := c.PreviewLifecycle(ctx, epoch, stack, action, preview.JournalID)
		if e != nil || p.SelectionDigest == nil {
			t.Fatal("lifecycle preview", action, e)
		}
		request := fmt.Sprintf("%032x", i+2)
		r, e := c.ApplyLifecycle(ctx, epoch, stack, action, *p.SelectionDigest, request, p.PriorRequestID, preview.JournalID)
		if e != nil || r.State != "succeeded" || r.Action != action {
			t.Fatal("lifecycle apply", action, e, r)
		}
		f, e := c.FenceDeployment(ctx, epoch, request, stack, preview.JournalID)
		if e != nil || !reflect.DeepEqual(f, r) {
			t.Fatal("fence lost existing result", e, f, r)
		}
		running, currentStart := inspect()
		if (action == "stop" && running) || (action != "stop" && (!running || currentStart == started)) {
			t.Fatal("receipt did not match actual lifecycle state", action, running)
		}
		started = currentStart
		// Require an observed journal-bound HTTP conflict, not any transport error.
		// This denial is last since it can retire the signed transport proof.
		if i == 3 {
			payload, _ := json.Marshal(map[string]string{"stack": stack, "selectionDigest": *p.SelectionDigest, "requestId": request, "priorRequestId": p.PriorRequestID, "confirm": action})
			req, _ := http.NewRequestWithContext(ctx, "POST", c.baseURL+"/v1/deploy/"+action, bytes.NewReader(payload))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set(journalHeader, preview.JournalID)
			resp, err := c.do(req)
			if err != nil {
				t.Fatal("replay did not reach agent", err)
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusConflict || resp.Header.Get(journalHeader) != preview.JournalID {
				t.Fatal("missing journal-bound replay denial", resp.StatusCode)
			}
			running, after := inspect()
			if !running || after != started {
				t.Fatal("duplicate changed container start identity")
			}
		}
		t.Logf("%s state=%s effects=%s", action, r.State, r.Effects)
	}

	// Delimit failure at a durable boundary, not by racing a fixed sleep.
	open := func(p *Pairing, deploy string) (*Client, string) {
		t.Helper()
		deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		for deadline.Err() == nil {
			next, epoch, err := p.OpenDeploymentCurrent(ctx, deadline, address, deploy, func(context.Context) bool { return true })
			if err == nil {
				return next, epoch
			}
			time.Sleep(40 * time.Millisecond)
		}
		t.Fatal("could not reopen pinned agent session")
		return nil, ""
	}
	c.Close()
	c, epoch = open(pair, token)
	p, e := c.PreviewLifecycle(ctx, epoch, stack, "stop", preview.JournalID)
	if e != nil || p.SelectionDigest == nil {
		t.Fatal("crash fixture preview", e)
	}
	const interrupted = "0000000000000000000000000000000a"
	resultCh := make(chan error, 1)
	go func(writer *Client, epoch string) {
		_, err := writer.ApplyLifecycle(ctx, epoch, stack, "stop", *p.SelectionDigest, interrupted, p.PriorRequestID, preview.JournalID)
		resultCh <- err
	}(c, epoch)
	// Observe the atomically written synthetic journal, without consuming the HTTP session or submitting another operation.
	admitted := false
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		raw, err := os.ReadFile(filepath.Join(dir, "history", "operations.json"))
		var history struct {
			JournalID  string
			Operations []DeploymentStatus
		}
		if err == nil && json.Unmarshal(raw, &history) == nil && history.JournalID == preview.JournalID {
			for _, s := range history.Operations {
				if s.RequestID == interrupted && s.Stack == stack && s.State == "pending" && s.Action == "stop" {
					admitted = true
					break
				}
			}
		}
		if admitted {
			break
		}
		select {
		case err := <-resultCh:
			t.Fatalf("request finished before admission observation: %v", err)
		default:
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !admitted {
		t.Fatal("did not observe an admitted running request; refusing to claim crash coverage")
	}
	stopAgent()
	if err := <-resultCh; err == nil {
		t.Fatal("lost write reported success")
	}
	c.Close()

	// Restart on the original daemon/journal; rotate deploy authority only.
	rotated := newToken()
	if err := os.WriteFile(tokenFile, []byte(rotated), 0600); err != nil {
		t.Fatal(err)
	}
	startAgent()
	old, oldEpoch := open(pair, token)
	if _, err := old.DeploymentJournal(ctx, oldEpoch); err == nil {
		t.Fatal("revoked deploy token still authorized")
	}
	old.Close()
	recovered, recoveredEpoch := open(pair, rotated)
	readUnknown := func(client *Client, epoch string) {
		t.Helper()
		status, err := client.JournalDeploymentStatus(ctx, epoch, interrupted, stack, preview.JournalID)
		if err != nil || status.State != "unknown" || status.Effects != "unknown" {
			t.Fatal("expected durable unknown", status, err)
		}
		// PreviewLifecycle intentionally collapses non-success responses to
		// ErrProtocol. Verify the actual journal-bound denial on the wire.
		body, err := json.Marshal(map[string]string{"stack": stack})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, client.baseURL+"/v1/deploy/restart-preview", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(journalHeader, preview.JournalID)
		resp, err := client.do(req)
		if err != nil {
			t.Fatal("journal-bound preview transport", err)
		}
		defer resp.Body.Close()
		denial, err := io.ReadAll(io.LimitReader(resp.Body, 256))
		if err != nil || resp.StatusCode != http.StatusConflict || string(denial) != "managed deployment unavailable or uncertain\n" {
			t.Fatalf("expected uncertain deployment denial, got HTTP %d (%v)", resp.StatusCode, err)
		}
	}
	readUnknown(recovered, recoveredEpoch)
	recovered.Close()

	// Retire only the monitor bearer. Deploy sessions also require the signed
	// monitor proof: the existing deploy bearer alone cannot reopen a session.
	stopAgent()
	if err := os.WriteFile(filepath.Join(credentials, "token"), []byte(newToken()), 0600); err != nil {
		t.Fatal(err)
	}
	raw, e = command(append(args, "--print-https-pairing")...).Output()
	if e != nil {
		t.Fatal("rotated pairing export", e)
	}
	fresh, e := ParsePairing(raw)
	if e != nil {
		t.Fatal(e)
	}
	startAgent()
	proof, epoch := open(fresh, rotated)
	defer proof.Close()
	if revoked, _, err := pair.Open(ctx, ctx, address); err == nil {
		revoked.Close()
		t.Fatal("revoked monitor pairing still authorized")
	}
	readUnknown(proof, epoch)
	t.Log("Admitted stop recovered as unknown; replacement writes blocked; deploy and monitor rotation verified on original journal.")
	proof.Close()
	stopAgent()
	// A separate synthetic full ledger; never truncate, prune or roll back
	// the real exercise journal to simulate an operational recovery.
	path := filepath.Join(dir, "history", "operations.json")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fullDir := filepath.Join(dir, "full-history")
	if err := os.Mkdir(fullDir, 0700); err != nil {
		t.Fatal(err)
	}
	makeCapacityFixture(t, source, fullDir)
	for i := range args {
		if args[i] == "--https-apply-state" {
			args[i+1] = fullDir
			break
		}
	}
	startAgent()
	full, fullEpoch := open(fresh, rotated)
	defer full.Close()
	if _, err := full.FenceDeployment(ctx, fullEpoch, "00000000000000000000000000100000", "capacity-probe", preview.JournalID); !errors.Is(err, ErrJournalCapacity) {
		t.Fatalf("expected journal-bound capacity refusal: %v", err)
	}
	// The 507 retires the request session. Reauthenticate on the pinned
	// endpoint; recover by reading the original ID, never retrying a write.
	full.Close()
	reopened, epoch := open(fresh, rotated)
	defer reopened.Close()
	readUnknown(reopened, epoch)
	unchanged, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(source, unchanged) {
		t.Fatal("original journal changed")
	}
	t.Log("Full journal refused an additional fence; original admitted request remained readable and unknown.")
}
