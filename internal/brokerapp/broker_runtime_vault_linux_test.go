//go:build linux

package brokerapp

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/secrets"
)

func TestBrokerRuntimeLocalVault(t *testing.T) {
	if os.Getenv("BRINE_BROKER_RUNTIME_TEST") != "1" {
		t.Skip("explicit disposable runtime grant required")
	}
	t.Setenv("BRINE_BROKER_RUNTIME_PROVIDER", "vault")
	TestBrokerRuntimeLocalFile(t)
}

func TestBrokerRuntimeLocalVaultColdCopy(t *testing.T) {
	if os.Getenv("BRINE_BROKER_TEST_VAULT_COLD_COPY") != "1" {
		t.Skip("explicit disposable Vault recovery grant required")
	}
	if os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" || os.Getenv("GITHUB_ACTIONS") != "true" ||
		os.Getenv("BRINE_VAULT_TEST_DAEMON") == "" || os.Getenv("BRINE_BROKER_RUNTIME_TEST") != "1" ||
		os.Getenv("BROKER_TEST_ROOT") == "" || os.Getenv("BROKER_TEST_PROFILE") != "" || os.Getenv("BRINE_BROKER_RUNTIME_TRANSPORT") != "" {
		t.Fatal("Vault cold-copy qualification requires its disposable hosted native Docker fixture")
	}
	t.Setenv("BRINE_BROKER_RUNTIME_PROVIDER", "vault")
	testBrokerRuntimeLocal(t, true)
}

// Restore starts a replacement still sealed and returns the explicit unseal
// step, so the caller can check real provider denial in between.
func runtimeVaultProvider(t *testing.T, ctx context.Context, fixture string, value []byte, persistent bool) (*secrets.VaultConfig, func() func()) {
	t.Helper()
	dir := filepath.Join(fixture, "vault")
	if os.Mkdir(dir, 0700) != nil {
		t.Fatal("vault fixture mkdir")
	}
	public, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "broker-runtime-vault"}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, public, key)
	if err != nil {
		t.Fatal(err)
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	priv, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, b []byte) {
		t.Helper()
		if os.WriteFile(filepath.Join(dir, name), b, 0600) != nil {
			t.Fatal("private fixture write failed")
		}
	}
	write("server.crt", cert)
	write("server.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}))
	storage := `storage "inmem" {}`
	store := ""
	if persistent {
		store = filepath.Join(fixture, "vault-store")
		if os.Mkdir(store, 0700) != nil {
			t.Fatal("private Vault store mkdir")
		}
		storage = `storage "file" { path = "/vault-storage" }`
	}
	write("server.hcl", []byte("disable_mlock = true\n"+storage+"\nlistener \"tcp\" { address = \"0.0.0.0:8200\"\n tls_cert_file = \"/fixture/server.crt\"\n tls_key_file = \"/fixture/server.key\" }\napi_addr = \"https://127.0.0.1:8200\"\n"))
	name := "broker-vault-" + filepath.Base(fixture)
	image := "hashicorp/vault@sha256:268bb80aa9c6d13d65fcfa05c0c268caca068952240a8087291a6ce0b66e3a10"
	docker := func(ctx context.Context, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "docker", append([]string{"--host", "unix:///var/run/docker.sock"}, args...)...)
	}
	start := func(name, store, hostPort string) (string, string) {
		t.Helper()
		args := []string{"run", "-d", "--pull=never", "--name", name, "--label", "brine.broker.qualifier=true", "--user", "0:0", "--cap-drop=ALL", "--security-opt", "no-new-privileges", "--memory", "192m", "--cpus", "1", "--publish", "127.0.0.1:" + hostPort + ":8200", "--mount", "type=bind,src=" + dir + ",dst=/fixture,readonly"}
		if store != "" {
			args = append(args, "--mount", "type=bind,src="+store+",dst=/vault-storage")
		}
		args = append(args, "--entrypoint", "vault", image, "server", "-config=/fixture/server.hcl", "-log-level=error")
		out, err := docker(ctx, args...).Output()
		id := strings.TrimSpace(string(out))
		if _, decodeErr := hex.DecodeString(id); err != nil || len(id) != 64 || decodeErr != nil {
			t.Fatal("isolated Vault startup failed or returned invalid identity")
		}
		if persistent {
			t.Cleanup(func() {
				cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				defer cancel()
				if docker(cleanup, "rm", "-f", id).Run() != nil {
					t.Error("could not remove exact synthetic Vault container")
				}
			})
		}
		out, err = docker(ctx, "port", id, "8200/tcp").Output()
		host, port, splitErr := net.SplitHostPort(strings.TrimSpace(string(out)))
		number, portErr := strconv.ParseUint(port, 10, 16)
		if err != nil || splitErr != nil || portErr != nil || number == 0 || host != "127.0.0.1" || (hostPort != "" && port != hostPort) {
			t.Fatal("Vault did not bind its exact loopback port")
		}
		return id, port
	}
	id, port := start(name, store, "")
	endpoint := "https://127.0.0.1:" + port
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(cert)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}, Timeout: 3 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	waitHealth := func(expected ...int) {
		t.Helper()
		for n := 0; n < 60; n++ {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/v1/sys/health", nil)
			if err != nil {
				t.Fatal("Vault health request invalid")
			}
			r, err := client.Do(req)
			if err == nil {
				r.Body.Close()
				for _, code := range expected {
					if r.StatusCode == code {
						return
					}
				}
				t.Fatal("unexpected Vault health status", r.StatusCode)
			}
			select {
			case <-ctx.Done():
				t.Fatal("Vault startup canceled")
			case <-time.After(200 * time.Millisecond):
			}
		}
		t.Fatal("Vault HTTPS never became ready")
	}
	waitHealth(http.StatusNotImplemented)
	token := ""
	post := func(path string, input any, output any) {
		t.Helper()
		b, e := json.Marshal(input)
		if e != nil {
			t.Fatal(e)
		}
		defer clear(b)
		request, e := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+path, bytes.NewReader(b))
		if e != nil {
			t.Fatal(e)
		}
		request.Header.Set("Content-Type", "application/json")
		if token != "" && path != "/v1/sys/unseal" {
			request.Header.Set("X-Vault-Token", token)
		}
		res, e := client.Do(request)
		if e != nil {
			t.Fatal("Vault API transport failed")
		}
		defer res.Body.Close()
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			t.Fatal("Vault API denied fixture setup", res.StatusCode)
		}
		if output != nil && json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(output) != nil {
			t.Fatal("Vault API malformed setup reply")
		}
	}
	var initialized struct {
		Keys      []string `json:"keys"`
		RootToken string   `json:"root_token"`
	}
	post("/v1/sys/init", map[string]int{"secret_shares": 1, "secret_threshold": 1}, &initialized)
	if len(initialized.Keys) != 1 || initialized.RootToken == "" {
		t.Fatal("Vault init incomplete")
	}
	token = initialized.RootToken
	post("/v1/sys/unseal", map[string]string{"key": initialized.Keys[0]}, nil)
	post("/v1/sys/mounts/secret", map[string]any{"type": "kv", "options": map[string]string{"version": "2"}}, nil)
	post("/v1/secret/data/approved/password", map[string]any{"data": map[string]string{"value": string(value)}}, nil)
	var restore func() func()
	if persistent {
		const policy = "fixture-read"
		post("/v1/sys/policies/acl/"+policy, map[string]string{"policy": `path "secret/data/approved/password" { capabilities = ["read"] }`}, nil)
		var readOnly struct {
			Auth struct {
				ClientToken string `json:"client_token"`
			} `json:"auth"`
		}
		post("/v1/auth/token/create-orphan", map[string]any{"policies": []string{policy}, "no_default_policy": true, "renewable": false, "ttl": "15m"}, &readOnly)
		if readOnly.Auth.ClientToken == "" || readOnly.Auth.ClientToken == token {
			t.Fatal("Vault fixture read token was not issued")
		}
		token = readOnly.Auth.ClientToken
		restore = func() func() {
			t.Helper()
			client.CloseIdleConnections()
			if docker(ctx, "stop", "-t", "15", id).Run() != nil {
				t.Fatal("could not stop original exact Vault fixture")
			}
			out, err := docker(ctx, "inspect", "--format", "{{.Id}} {{.State.Status}} {{.State.ExitCode}}", id).Output()
			if err != nil || strings.TrimSpace(string(out)) != id+" exited 0" {
				t.Fatal("original Vault fixture did not shut down cleanly")
			}
			backup := filepath.Join(fixture, "vault-backup")
			recovered := filepath.Join(fixture, "vault-recovered")
			// Both destinations are new private siblings; neither includes Brine
			// state, Dill state, TLS files, or the file holding the read token.
			for _, dest := range []string{backup, recovered} {
				if _, err := os.Lstat(dest); !os.IsNotExist(err) {
					t.Fatal("Vault cold-copy destination is not new")
				}
			}
			if exec.CommandContext(ctx, "cp", "-a", "--", store, backup).Run() != nil ||
				exec.CommandContext(ctx, "cp", "-a", "--", backup, recovered).Run() != nil ||
				exec.CommandContext(ctx, "diff", "-qr", "--", store, recovered).Run() != nil {
				t.Fatal("Vault cold copy failed or differed")
			}
			for _, dir := range []string{store, backup, recovered} {
				info, err := os.Lstat(dir)
				if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
					t.Fatal("Vault store directory is not private")
				}
			}
			replacement, _ := start(name+"-recovered", recovered, port)
			if replacement == id {
				t.Fatal("Vault recovery did not start a replacement container")
			}
			waitHealth(http.StatusServiceUnavailable) // initialized but sealed; never initialize again
			return func() {
				t.Helper()
				post("/v1/sys/unseal", map[string]string{"key": initialized.Keys[0]}, nil)
				waitHealth(http.StatusOK)
			}
		}
	}
	write("token", []byte(token))
	t.Setenv("SSL_CERT_FILE", filepath.Join(dir, "server.crt"))
	t.Logf("real Vault KVv2 fixture ready: container=%s image=%s TLS verified", name, image)
	return &secrets.VaultConfig{Endpoint: endpoint, Mount: "secret", PathPrefix: "approved", TokenFile: secrets.FileRef{Path: filepath.Join(dir, "token")}}, restore
}
