package recoverymail

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/mail"
	"net/smtp"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	ErrConfig      = errors.New("invalid recovery mail configuration")
	ErrInput       = errors.New("invalid recovery mail recipient or code")
	ErrUnavailable = errors.New("recovery message not submitted")
	ErrUnknown     = errors.New("recovery message submission unconfirmed; do not automatically retry")
	codePattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

type Config struct {
	Address            string // operator-controlled TLS relay host:port; never from a request
	From               string
	Username, Password string // optional SMTP PLAIN, only inside verified TLS
}

type Sender struct {
	config Config
	host   string
	roots  *x509.CertPool
}

// New uses system roots. The caller must supply a dedicated trusted relay.
func New(c Config) (*Sender, error) { return newSender(c, nil) }

// NewWithRelayCA confines this sender to a deployment-provided PEM trust bundle.
func NewWithRelayCA(c Config, pem string) (*Sender, error) {
	roots := x509.NewCertPool()
	if len(pem) > 64*1024 || !roots.AppendCertsFromPEM([]byte(pem)) {
		return nil, ErrConfig
	}
	return newSender(c, roots)
}
func newSender(c Config, roots *x509.CertPool) (*Sender, error) {
	host, port, err := net.SplitHostPort(c.Address)
	n, e := strconv.Atoi(port)
	if err != nil || e != nil || host == "" || n < 1 || n > 65535 || !ValidMailbox(c.From) || (c.Username == "") != (c.Password == "") || strings.ContainsRune(c.Username+c.Password, 0) {
		return nil, ErrConfig
	}
	return &Sender{c, host, roots}, nil
}

// ValidMailbox reports whether s is a single address supported by this relay client.
func ValidMailbox(s string) bool {
	if len(s) == 0 || len(s) > 254 {
		return false
	}
	for _, c := range s {
		if c <= 32 || c >= 127 {
			return false
		}
	}
	a, e := mail.ParseAddress(s)
	return e == nil && a.Name == "" && a.Address == s && !strings.ContainsAny(s, `<>(),;:\"[]`)
}

// Send accepts only the account's already registered mailbox, not an address
// supplied by the person requesting recovery. Nil means accepted by the relay,
// not delivered to the inbox. Never return raw SMTP replies (they may echo data).
func (s *Sender) Send(ctx context.Context, recipient, code string) error {
	if !ValidMailbox(recipient) || !codePattern.MatchString(code) {
		return ErrInput
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	d := tls.Dialer{Config: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: s.host, RootCAs: s.roots}}
	conn, e := d.DialContext(ctx, "tcp", s.config.Address)
	if e != nil {
		return ErrUnavailable
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if conn.SetDeadline(deadline) != nil {
		return ErrUnavailable
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	c, e := smtp.NewClient(conn, s.host)
	if e != nil {
		return ErrUnavailable
	}
	defer c.Close()
	if s.config.Username != "" {
		if c.Auth(smtp.PlainAuth("", s.config.Username, s.config.Password, s.host)) != nil {
			return ErrUnavailable
		}
	}
	if c.Mail(s.config.From) != nil || c.Rcpt(recipient) != nil {
		return ErrUnavailable
	}
	w, e := c.Data()
	if e != nil {
		return ErrUnavailable
	}
	msg := "From: " + s.config.From + "\r\nTo: " + recipient + "\r\nSubject: Brine password recovery\r\nDate: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\nContent-Type: text/plain; charset=us-ascii\r\n\r\nEnter this one-time code on your usual Brine sign-in site:\r\n\r\n" + code + "\r\n\r\nIf you did not request this, ignore this message.\r\n"
	if _, e = w.Write([]byte(msg)); e != nil {
		return ErrUnknown
	}
	if w.Close() != nil {
		return ErrUnknown
	}
	return nil
}
