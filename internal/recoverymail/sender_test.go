package recoverymail

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

func TestRealTLSRelay(t *testing.T) {
	for _, mode := range []string{"accepted", "unknown", "denied", "untrusted"} {
		t.Run(mode, func(t *testing.T) {
			cert := httptest.NewTLSServer(nil)
			defer cert.Close()
			roots := x509.NewCertPool()
			if mode != "untrusted" {
				roots.AddCert(cert.Certificate())
			}
			ln, e := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: cert.TLS.Certificates, MinVersion: tls.VersionTLS12})
			if e != nil {
				t.Fatal(e)
			}
			defer ln.Close()
			code := strings.Repeat("a", 43)
			done := make(chan error, 1)
			go func() {
				done <- func() error {
					conn, e := ln.Accept()
					if e != nil {
						return e
					}
					defer conn.Close()
					conn.SetDeadline(time.Now().Add(3 * time.Second))
					rd := textproto.NewReader(bufio.NewReader(conn))
					say := func(s string) error { _, e := io.WriteString(conn, s+"\r\n"); return e }
					want := func(s string) error {
						line, e := rd.ReadLine()
						if e != nil || line != s {
							return errors.New("unexpected SMTP command")
						}
						return nil
					}
					if e := say("220 fixture ready"); e != nil {
						if mode == "untrusted" {
							return nil
						}
						return e
					}
					if mode == "untrusted" {
						return errors.New("untrusted TLS handshake completed")
					}
					if e := want("EHLO localhost"); e != nil {
						return e
					}
					say("250-fixture\r\n250 AUTH PLAIN")
					if e := want("AUTH PLAIN " + base64.StdEncoding.EncodeToString([]byte("\x00fixture\x00synthetic-only"))); e != nil {
						return e
					}
					say("235 authenticated")
					if e := want("MAIL FROM:<brine@example.invalid>"); e != nil {
						return e
					}
					say("250 ok")
					if e := want("RCPT TO:<member@example.invalid>"); e != nil {
						return e
					}
					if mode == "denied" {
						return say("550 not allowed " + code)
					}
					say("250 ok")
					if e := want("DATA"); e != nil {
						return e
					}
					say("354 proceed")
					msg, e := rd.ReadDotBytes()
					if e != nil {
						return e
					}
					if !strings.Contains(string(msg), "\n\n"+code+"\n") || !strings.Contains(string(msg), "To: member@example.invalid\n") {
						return errors.New("missing envelope or code")
					}
					if mode == "unknown" {
						return nil
					}
					return say("250 queued")
				}()
			}()
			s, e := newSender(Config{ln.Addr().String(), "brine@example.invalid", "fixture", "synthetic-only"}, roots)
			if e != nil {
				t.Fatal(e)
			}
			got := s.Send(context.Background(), "member@example.invalid", code)
			if e := <-done; e != nil {
				t.Fatal(e)
			}
			wants := map[string]error{"unknown": ErrUnknown, "denied": ErrUnavailable, "untrusted": ErrUnavailable}
			if !errors.Is(got, wants[mode]) {
				t.Fatal(mode, got)
			}
		})
	}
}
func TestRejectInputBeforeDial(t *testing.T) {
	s, e := New(Config{Address: "localhost:465", From: "brine@example.invalid"})
	if e != nil {
		t.Fatal(e)
	}
	code := strings.Repeat("a", 43)
	for _, v := range [][2]string{{"other@example.invalid\r\nBcc: x@example.invalid", code}, {"name <x@example.invalid>", code}, {"x@example.invalid", code + "\n"}} {
		if e := s.Send(context.Background(), v[0], v[1]); !errors.Is(e, ErrInput) {
			t.Fatal("invalid input did not fail validation")
		}
	}
	for _, addr := range []string{"localhost", "localhost:65536", ":465"} {
		if _, e := New(Config{Address: addr, From: "brine@example.invalid"}); e != ErrConfig {
			t.Fatal(fmt.Sprintf("accepted %q", addr))
		}
	}
}
