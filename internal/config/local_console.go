package config

import (
	"errors"
	"net"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

func (c *Config) validateLocalConsole() error {
	if c.LocalConsoleOrigin == "" {
		return nil
	}
	// The switch also offers consoles on paired Docker hosts, so it does not need
	// Brine's own engine to be Docker. Only a Docker engine gets a local console.
	if c.NoAuth || c.Dev {
		return errors.New("the console switch requires authentication and no dev mode")
	}
	if c.Engine == "docker" {
		socket := strings.TrimPrefix(c.EngineSocket, "unix://")
		if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || socket == "/" || strings.ContainsAny(socket, "\x00\r\n?#%") {
			return errors.New("local console requires an explicitly configured local Unix engine socket")
		}
	}
	o, err := url.Parse(c.LocalConsoleOrigin)
	if err != nil || o.Hostname() == "" || o.User != nil || c.LocalConsoleOrigin != o.Scheme+"://"+o.Host || strings.ToLower(o.Host) != o.Host || strings.HasSuffix(o.Host, ":") {
		return errors.New("local console requires an exact browser origin without a path, user info or query")
	}
	if port := o.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port || (o.Scheme == "https" && n == 443) || (o.Scheme == "http" && n == 80) {
			return errors.New("local console origin must use a canonical port")
		}
	}
	switch o.Scheme {
	case "https":
		if !c.SecureCookies {
			return errors.New("local console HTTPS origin requires secure cookies")
		}
	case "http":
		if ip := net.ParseIP(o.Hostname()); ip == nil || !ip.IsLoopback() || c.SecureCookies {
			return errors.New("local console plain HTTP is allowed only on a literal loopback origin without secure cookies")
		}
	default:
		return errors.New("local console origin must use HTTPS or loopback HTTP")
	}
	return nil
}
