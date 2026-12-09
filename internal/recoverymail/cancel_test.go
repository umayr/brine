package recoverymail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The relay establishes TLS but withholds its greeting. Cancellation must
// interrupt the SMTP read, not merely the preceding TLS dial.
func TestCancelWhileWaitingForGreeting(t *testing.T) {
	cert := httptest.NewTLSServer(nil)
	defer cert.Close()
	roots := x509.NewCertPool()
	roots.AddCert(cert.Certificate())
	ln, e := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: cert.TLS.Certificates, MinVersion: tls.VersionTLS12})
	if e != nil {
		t.Fatal(e)
	}
	defer ln.Close()
	s, e := newSender(Config{Address: ln.Addr().String(), From: "brine@example.invalid"}, roots)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sent := make(chan error, 1)
	go func() { sent <- s.Send(ctx, "member@example.invalid", strings.Repeat("a", 43)) }()
	conn, e := ln.Accept()
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if e := conn.(*tls.Conn).Handshake(); e != nil {
		t.Fatal(e)
	}
	cancel()
	select {
	case err := <-sent:
		if !errors.Is(err, ErrUnavailable) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("SMTP read ignored cancellation")
	}
}
