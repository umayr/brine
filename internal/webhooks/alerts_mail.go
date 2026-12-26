package webhooks

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/netip"
	"net/smtp"
	"net/textproto"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// How a mail server is spoken to.
const (
	MailStartTLS = "starttls"
	MailTLS      = "tls"  // from the first byte
	MailPlain    = "none" // a private network only, and a password only to this machine
)

var mailPorts = map[string]int{MailStartTLS: 587, MailTLS: 465, MailPlain: 25}

// AlertMail is what may be shown of an e-mail destination besides its server.
// The password is sealed like any key.
type AlertMail struct {
	Port       int      `json:"port"`
	Encryption string   `json:"encryption"`
	User       string   `json:"user,omitempty"`
	From       string   `json:"from"`
	To         []string `json:"to"`
}

// ToList is the recipients as they are typed.
func (m *AlertMail) ToList() string { return strings.Join(m.To, ", ") }

// PortField is the port where it is not the usual one, so that another
// encryption brings its own.
func (m *AlertMail) PortField() string {
	if m.Port == mailPorts[m.Encryption] {
		return ""
	}
	return strconv.Itoa(m.Port)
}

// MailInput is what the owner sends of an e-mail destination. An empty Port is
// the usual one, and To is one address or several with commas between.
type MailInput struct{ Port, Encryption, User, From, To string }

const maxRecipients = 20

var hostName = regexp.MustCompile(`^[A-Za-z0-9_]([A-Za-z0-9_.-]*[A-Za-z0-9_.])?$`)

// mailServer checks a server's name by the rules of the other addresses.
func mailServer(host string, private bool) bool {
	if ip, e := netip.ParseAddr(host); e == nil {
		if ip.Zone() != "" {
			return false
		}
	} else if len(host) > 253 || !hostName.MatchString(host) {
		return false
	}
	return validateDestination("https://"+net.JoinHostPort(host, "443"), private) == nil
}

// thisMachine are the names a password may go to without encryption.
func thisMachine(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// mailAddress says whether s is one bare address, which can add nothing to a
// header or a command.
func mailAddress(s string) bool {
	if len(s) > 254 || strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return false
	}
	a, e := mail.ParseAddress(s)
	return e == nil && a.Address == s
}

// applyMail checks the mail fields of in against what is saved.
func (in AlertInput) applyMail(old AlertDestination, secret alertSecret, server string) (*AlertMail, alertSecret, error) {
	invalid := func(words string) (*AlertMail, alertSecret, error) { return nil, secret, AlertInvalid(words) }
	m := &AlertMail{Encryption: in.Mail.Encryption, User: strings.TrimSpace(in.Mail.User), From: strings.TrimSpace(in.Mail.From)}
	if server == "" {
		server = secret.URL
	}
	server = strings.TrimSuffix(strings.TrimPrefix(server, "["), "]")
	if m.Encryption == "" {
		m.Encryption = MailStartTLS
	}
	if m.Port = mailPorts[m.Encryption]; m.Port == 0 {
		return invalid("Choose an encryption.")
	}
	if port := strings.TrimSpace(in.Mail.Port); port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 {
			return invalid("The port is a number from 1 to 65535.")
		}
		m.Port = n
	}
	switch {
	case !mailServer(server, in.Private) && in.Private:
		return invalid("Enter the name or private address of the mail server, without a port.")
	case !mailServer(server, false) && !in.Private:
		return invalid("Enter the name or address of the mail server, without a port. For one on this machine or a private network, say so under Connection.")
	case m.Encryption == MailPlain && !in.Private:
		return invalid("Without encryption the server has to be on this machine or a private network. Say so under Connection.")
	case m.Encryption == MailPlain && m.User != "" && !thisMachine(server):
		return invalid("A password is sent without encryption only to localhost. Choose an encryption, or leave the user name empty.")
	}
	if !mailAddress(m.From) {
		return invalid("Enter one address to send from.")
	}
	for _, to := range strings.FieldsFunc(in.Mail.To, func(r rune) bool { return r == ',' || r == ';' || unicode.IsSpace(r) }) {
		if !mailAddress(to) {
			return invalid("Enter the recipients as addresses with commas between.")
		}
		if !slices.Contains(m.To, to) {
			m.To = append(m.To, to)
		}
	}
	if len(m.To) == 0 || len(m.To) > maxRecipients {
		return invalid("Enter 1 to 20 recipients.")
	}
	// A saved password is never sent to another server, or less protected.
	if server != secret.URL || old.Mail != nil && (old.Mail.Port != m.Port || old.Mail.Encryption != m.Encryption) {
		secret.URL, secret.Key = server, ""
	}
	password := in.Key
	if len(password) > 512 || len(m.User) > 320 || strings.ContainsFunc(m.User+password, unicode.IsControl) {
		return invalid("The user name or password is too long or has a character that cannot be sent.")
	}
	if m.User == "" {
		if password != "" {
			return invalid("Enter the user name that the password belongs to.")
		}
		secret.Key = ""
		return m, secret, nil
	}
	if password != "" {
		secret.Key = password
	}
	if secret.Key == "" {
		return invalid("Enter the password. A saved one is kept only for the same server, port and encryption.")
	}
	return m, secret, nil
}

// mailStep is how long each step with a mail server may take, and mailLimit all
// of them together.
var mailStep = 10 * time.Second

const mailLimit = time.Minute

// mailFailure says in words what an answer to a step means. It never repeats
// what the server said. A 5xx is final; all else is tried again.
func mailFailure(e error, refused string) sinkResult {
	var answer *textproto.Error
	if errors.As(e, &answer) {
		return sinkResult{category: refused, retry: answer.Code < 500}
	}
	var network net.Error
	if errors.As(e, &network) && network.Timeout() {
		return sinkResult{category: "The mail server did not answer in time.", retry: true}
	}
	return sinkResult{category: "The connection to the mail server broke.", retry: true}
}

func tlsFailure(e error) sinkResult {
	var certificate *tls.CertificateVerificationError
	if errors.As(e, &certificate) {
		return sinkResult{category: "The mail server's certificate could not be verified.", retry: true}
	}
	var network net.Error
	if errors.As(e, &network) && network.Timeout() {
		return mailFailure(e, "")
	}
	return sinkResult{category: "No encrypted connection could be made. Check the port and encryption.", retry: true}
}

// sendMail hands one message to the destination's mail server.
func (s *alerts) sendMail(ctx context.Context, d savedDestination, m alertMessage) sinkResult {
	host, settings := d.secret.URL, d.Mail
	if !mailServer(host, d.Private) || settings.Encryption == MailPlain && (!d.Private || settings.User != "" && !thisMachine(host)) || mailPorts[settings.Encryption] == 0 {
		return sinkResult{category: "The address is not allowed."}
	}
	ctx, cancel := context.WithTimeout(ctx, mailLimit)
	defer cancel()
	dial := s.mailDial
	if d.Private {
		dial = s.privateMailDial
	}
	dialing, dialed := context.WithTimeout(ctx, mailStep)
	defer dialed()
	conn, e := dial(dialing, "tcp", net.JoinHostPort(host, strconv.Itoa(settings.Port)))
	if errors.Is(e, errDestination) {
		return sinkResult{category: refusedWords(d), retry: true}
	}
	if e != nil {
		return sinkResult{category: "Cannot connect to the mail server.", retry: true}
	}
	defer conn.Close()
	// Also ends a step that waits when Brine stops or the request ends.
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	if settings.Encryption == MailPlain && settings.User != "" {
		if a, ok := conn.RemoteAddr().(*net.TCPAddr); !ok || !a.IP.IsLoopback() {
			return sinkResult{category: "A password is sent without encryption only to this machine."}
		}
	}
	step := func() { _ = conn.SetDeadline(time.Now().Add(mailStep)) }
	secure := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12, RootCAs: s.mailRoots}
	step()
	spoken := conn
	if settings.Encryption == MailTLS {
		encrypted := tls.Client(conn, secure)
		if e := encrypted.HandshakeContext(ctx); e != nil {
			return tlsFailure(e)
		}
		spoken = encrypted
	}
	step()
	c, e := smtp.NewClient(spoken, host)
	if e != nil {
		return mailFailure(e, "The mail server did not take the connection.")
	}
	step()
	if e := c.Hello("localhost"); e != nil {
		return mailFailure(e, "The mail server did not take the connection.")
	}
	if settings.Encryption == MailStartTLS {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return sinkResult{category: "The mail server does not offer STARTTLS."}
		}
		step()
		if e := c.StartTLS(secure); e != nil {
			var answer *textproto.Error
			if errors.As(e, &answer) {
				return mailFailure(e, "The mail server refused STARTTLS.")
			}
			return tlsFailure(e)
		}
	}
	if settings.User != "" {
		if _, ways := c.Extension("AUTH"); !slices.Contains(strings.Fields(strings.ToUpper(ways)), "PLAIN") {
			return sinkResult{category: "The mail server does not offer password sign-in (PLAIN)."}
		}
		step()
		if e := c.Auth(smtp.PlainAuth("", settings.User, d.secret.Key, host)); e != nil {
			return mailFailure(e, "Sign-in was refused.")
		}
	}
	step()
	if e := c.Mail(settings.From); e != nil {
		var answer *textproto.Error
		if errors.As(e, &answer) && answer.Code == 530 {
			return mailFailure(e, "The mail server asks for a user name and password.")
		}
		return mailFailure(e, "The sender was refused.")
	}
	const recipientRefused = "A recipient was refused."
	accepted, later := 0, false
	for _, to := range settings.To {
		step()
		e := c.Rcpt(to)
		if e == nil {
			accepted++
			continue
		}
		var answer *textproto.Error
		if !errors.As(e, &answer) {
			return mailFailure(e, recipientRefused)
		}
		later = later || answer.Code < 500
	}
	if accepted == 0 {
		return sinkResult{category: recipientRefused, retry: later}
	}
	const messageRefused = "The mail server refused the message."
	step()
	w, e := c.Data()
	if e != nil {
		return mailFailure(e, messageRefused)
	}
	step()
	if _, e := w.Write(mailMessage(settings, m, s.now())); e != nil {
		return mailFailure(e, messageRefused)
	}
	if e := w.Close(); e != nil {
		return mailFailure(e, messageRefused)
	}
	// The message is taken: what follows changes nothing.
	step()
	_ = c.Quit()
	if accepted < len(settings.To) {
		// Not again, which would repeat it to those who have it.
		return sinkResult{category: recipientRefused}
	}
	return sinkResult{}
}

// mailMessage is the message as sent. Names of stacks and containers are only
// in the body, which is encoded.
func mailMessage(settings *AlertMail, m alertMessage, at time.Time) []byte {
	var b bytes.Buffer
	header := func(name, value string) { b.WriteString(name + ": " + value + "\r\n") }
	header("Date", at.Format(time.RFC1123Z))
	header("From", "<"+settings.From+">")
	header("To", "<"+strings.Join(settings.To, ">,\r\n <")+">")
	header("Subject", mime.QEncoding.Encode("utf-8", m.Title))
	header("Message-ID", "<"+newID("")+"@"+settings.From[strings.LastIndex(settings.From, "@")+1:]+">")
	header("Auto-Submitted", "auto-generated")
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	b.WriteString("\r\n")
	text := m.Text
	if m.Link != "" {
		text += "\n\n" + m.Link
	}
	body := quotedprintable.NewWriter(&b)
	_, _ = body.Write([]byte(text + "\n"))
	_ = body.Close()
	return b.Bytes()
}
