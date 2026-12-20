package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// HealthAddressFileEnv names the file where Brine writes the address it
// listens on, once it does. The image sets it, so that its health check
// (brine healthcheck) asks the port and address Brine was started with,
// which are flags. Unset, nothing is written.
const HealthAddressFileEnv = "BRINE_HEALTHCHECK_ADDRESS_FILE"

// writeHealthAddress records the listen address for the health check.
func writeHealthAddress(addr string) error {
	path := os.Getenv(HealthAddressFileEnv)
	if path == "" {
		return nil
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".brine-address-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(addr + "\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// Healthcheck asks the running Brine's /api/health at the address it wrote,
// and fails unless it answers 200 within the timeout. An address on every
// interface is asked on IPv4 loopback, then IPv6 loopback if that does not
// answer, both within the timeout.
func Healthcheck(ctx context.Context, timeout time.Duration) error {
	path := os.Getenv(HealthAddressFileEnv)
	if path == "" {
		return fmt.Errorf("%s is not set", HealthAddressFileEnv)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("Brine has not written where it listens: %w", err)
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(string(raw)))
	if err != nil {
		return fmt.Errorf("listen address: %w", err)
	}
	// Brine writes the address it bound, a literal IP: a name is never
	// resolved.
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("listen address %q is not an IP address", host)
	}
	hosts := []string{host}
	if ip.IsUnspecified() {
		// Go reports a wildcard bind as [::] even when it serves IPv4 only,
		// as on a host with IPv6 disabled: IPv4 loopback first, then IPv6.
		hosts = []string{"127.0.0.1", "::1"}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var errs []error
	for _, host := range hosts {
		answered, err := askHealth(ctx, net.JoinHostPort(host, port))
		if answered || err == nil {
			return err
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// askHealth asks /api/health at addr. answered reports that Brine answered,
// whatever it said; an error without an answer is worth trying elsewhere.
func askHealth(ctx context.Context, addr string) (answered bool, err error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/api/health", nil)
	if err != nil {
		return false, err
	}
	// Only Brine's own answer counts: no proxy, and a redirect is not
	// followed (it is not a 200).
	client := &http.Client{
		Transport:     &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	response, err := client.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return true, fmt.Errorf("health: HTTP %d", response.StatusCode)
	}
	return true, nil
}
