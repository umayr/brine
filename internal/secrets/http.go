package secrets

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"unicode/utf8"
)

const maxCABytes = 1 << 20

// client is the one that trusts the certificates in f, or shared without f.
func (f *CAFile) client(shared *http.Client, prefix string) (*http.Client, error) {
	if f == nil {
		return shared, nil
	}
	refused := func(says string) (*http.Client, error) {
		return nil, &ConfigError{prefix + "caFile.path " + says}
	}
	if !validFileRef(FileRef{f.Path}) {
		return refused(fileRule)
	}
	info, err := os.Stat(f.Path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCABytes {
		return refused("must be a file of at most 1 MiB that Brine can read")
	}
	if info.Mode().Perm()&0o022 != 0 {
		return refused("must not be writable by its group or others")
	}
	pem, err := os.ReadFile(f.Path)
	if err != nil {
		return refused("must be a file of at most 1 MiB that Brine can read")
	}
	return clientFromPEM(shared, pem, prefix, "caFile.path")
}

// caClient trusts the pasted PEM when it is set, else the file, else the shared
// client. A connection may name one authority only.
func caClient(shared *http.Client, file *CAFile, pem, prefix string) (*http.Client, error) {
	if pem != "" {
		if file != nil {
			return nil, &ConfigError{prefix + "caPem cannot be set with caFile"}
		}
		if len(pem) > maxCABytes {
			return nil, &ConfigError{prefix + "caPem must be at most 1 MiB"}
		}
		if !onlyCertificates([]byte(pem)) {
			return nil, &ConfigError{prefix + "caPem must hold only certificates in PEM form"}
		}
		return clientFromPEM(shared, []byte(pem), prefix, "caPem")
	}
	return file.client(shared, prefix)
}

// clientFromPEM trusts the certificates in pem, or the shared client when pem
// is empty.
func clientFromPEM(shared *http.Client, pem []byte, prefix, field string) (*http.Client, error) {
	if len(pem) == 0 {
		return shared, nil
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		return nil, &ConfigError{prefix + field + " must hold certificates in PEM form"}
	}
	return newHTTPClient(nil, roots), nil
}

// onlyCertificates reports whether data is certificates in PEM form and nothing
// else. Text around them, which Decode skips, can be a private key: it must
// never be saved, backed up or shown.
func onlyCertificates(data []byte) bool {
	var certs []byte
	for block, rest := pem.Decode(data); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			return false
		}
		certs = append(certs, pem.EncodeToMemory(block)...)
	}
	unspaced := func(b []byte) []byte { return bytes.Join(bytes.Fields(b), nil) }
	return len(certs) > 0 && bytes.Equal(unspaced(certs), unspaced(data))
}

// newHTTPClient trusts the system's certificates when roots is nil.
func newHTTPClient(transport http.RoundTripper, roots *x509.CertPool) *http.Client {
	if transport == nil {
		transport = &http.Transport{
			// No proxies from the process environment. Verify against the
			// roots and the configured hostname; no insecure option.
			DialContext:            (&net.Dialer{Timeout: requestTimeout}).DialContext,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
			TLSHandshakeTimeout:    requestTimeout,
			ResponseHeaderTimeout:  requestTimeout,
			MaxResponseHeaderBytes: 32 << 10,
			DisableCompression:     true,
			IdleConnTimeout:        requestTimeout,
			MaxIdleConns:           16,
		}
	}
	return &http.Client{
		Transport: transport,
		Timeout:   requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func requestJSON(ctx context.Context, client *http.Client, method string, origin url.URL, route string, query url.Values, header, credential string, body []byte, dest any) error {
	origin.Path = route
	origin.RawQuery = query.Encode()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, origin.String(), reader)
	if err != nil {
		return ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if header != "" {
		req.Header.Set(header, credential)
	}
	res, err := client.Do(req)
	if err != nil {
		return ErrUnavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return ErrDenied
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusTooManyRequests:
		return ErrUnavailable
	default:
		if res.StatusCode >= 500 {
			return ErrUnavailable
		}
		return ErrInvalidResponse
	}
	if res.ContentLength > maxResponseBytes {
		return ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponseBytes+1))
	if err != nil {
		return ErrUnavailable
	}
	if len(data) > maxResponseBytes {
		return ErrTooLarge
	}
	if !utf8.Valid(data) || json.Unmarshal(data, dest) != nil {
		return ErrInvalidResponse
	}
	return nil
}

func readCredential(ctx context.Context, ref FileRef) (string, error) {
	data, err := readProtectedFile(ctx, ref, maxCredentialBytes)
	if err != nil {
		return "", err
	}
	// Accept one optional LF or CRLF, not whitespace or multiple lines.
	if bytes.HasSuffix(data, []byte("\r\n")) {
		data = data[:len(data)-2]
	} else {
		data = bytes.TrimSuffix(data, []byte("\n"))
	}
	credential := string(data)
	if !validCredential(credential) {
		return "", ErrDenied
	}
	return credential, nil
}

func validCredential(credential string) bool {
	if len(credential) == 0 || len(credential) > maxCredentialBytes {
		return false
	}
	for i := 0; i < len(credential); i++ {
		if credential[i] < '!' || credential[i] > '~' {
			return false
		}
	}
	return true
}

func stringValue(value string) (Value, error) {
	if len(value) > MaxValueBytes {
		return Value{}, ErrTooLarge
	}
	return newValue([]byte(value)), nil
}
