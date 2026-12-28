package webhooks

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/netip"
	"net/textproto"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umayr/brine/internal/testutil"
)

// mailFixture is a small mail server on this machine, with httptest's
// certificate.
type mailFixture struct {
	mode           string
	user, password string            // asked for when set
	answers        map[string]string // by verb, or a recipient's address
	silent         string            // the verb it stops answering at
	noSTARTTLS     bool
	certificate    tls.Certificate
	roots          *x509.CertPool
	port           int

	mu       sync.Mutex // held to change the above too, once it listens
	messages []string
	rcpts    [][]string
	said     []string
}

func newMailServer(t *testing.T, mode string) *mailFixture {
	t.Helper()
	web := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(web.Close)
	f := &mailFixture{mode: mode, answers: map[string]string{}, certificate: web.TLS.Certificates[0], roots: x509.NewCertPool()}
	f.roots.AddCert(web.Certificate())
	l, e := net.Listen("tcp", "127.0.0.1:0")
	testutil.OK(t, e)
	t.Cleanup(func() { l.Close() })
	f.port = l.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, e := l.Accept()
			if e != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *mailFixture) serve(conn net.Conn) {
	defer conn.Close()
	f.mu.Lock() // what the test has set by now
	answers := f.answers
	f.mu.Unlock()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	config := &tls.Config{Certificates: []tls.Certificate{f.certificate}}
	encrypted := false
	if f.mode == MailTLS {
		conn, encrypted = tls.Server(conn, config), true
	}
	text := textproto.NewConn(conn)
	say := func(verb, usual string) bool {
		if a := answers[verb]; a != "" {
			usual = a
		}
		_ = text.PrintfLine("%s", usual)
		return usual[0] == '2' || usual[0] == '3'
	}
	if f.silent == "GREETING" {
		_, _ = text.ReadLine()
		return
	}
	say("GREETING", "220 ready")
	signedIn, rcpts := false, []string{}
	for {
		line, e := text.ReadLine()
		if e != nil {
			return
		}
		verb, rest, _ := strings.Cut(line, " ")
		f.mu.Lock()
		f.said = append(f.said, verb)
		f.mu.Unlock()
		if verb == f.silent {
			_, _ = text.ReadLine()
			return
		}
		switch verb {
		case "EHLO":
			_ = text.PrintfLine("250-fixture")
			if f.mode == MailStartTLS && !encrypted && !f.noSTARTTLS {
				_ = text.PrintfLine("250-STARTTLS")
			}
			if f.user != "" {
				_ = text.PrintfLine("250-AUTH LOGIN PLAIN")
			}
			_ = text.PrintfLine("250 OK")
		case "STARTTLS":
			if say(verb, "220 go") {
				conn, encrypted = tls.Server(conn, config), true
				text = textproto.NewConn(conn)
			}
		case "AUTH":
			_, sent, _ := strings.Cut(rest, " ")
			plain, _ := base64.StdEncoding.DecodeString(sent)
			signedIn = string(plain) == "\x00"+f.user+"\x00"+f.password
			if signedIn {
				say(verb, "235 ok")
			} else {
				say(verb, "535 5.7.8 no, "+string(plain[1:]))
			}
		case "MAIL":
			if f.user != "" && !signedIn {
				say(verb, "530 sign in")
			} else {
				say(verb, "250 ok")
			}
		case "RCPT":
			to := rest[strings.Index(rest, "<")+1 : strings.Index(rest, ">")]
			if a := answers[to]; a != "" {
				_ = text.PrintfLine("%s", a)
				continue
			}
			rcpts = append(rcpts, to)
			say(verb, "250 ok")
		case "DATA":
			if !say(verb, "354 go") {
				continue
			}
			data, e := text.ReadDotBytes()
			if e != nil {
				return
			}
			if say("END", "250 taken") {
				f.mu.Lock()
				f.messages, f.rcpts = append(f.messages, string(data)), append(f.rcpts, rcpts)
				f.mu.Unlock()
			}
		case "QUIT":
			say(verb, "221 bye")
			return
		default:
			say(verb, "250 ok")
		}
	}
}

func (f *mailFixture) got() (messages []string, rcpts [][]string, said []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.messages), slices.Clone(f.rcpts), slices.Clone(f.said)
}

func (f *mailFixture) input() AlertInput {
	f.mu.Lock()
	defer f.mu.Unlock()
	return AlertInput{Kind: AlertEmail, Address: "127.0.0.1", Private: true, Key: f.password,
		Mail: MailInput{Port: strconv.Itoa(f.port), Encryption: f.mode, User: f.user, From: "brine@example.com", To: "a@example.com, b@example.org"}}
}

func mailService(t *testing.T, f *mailFixture) (*Service, *time.Time) {
	t.Helper()
	s := testService(t, 10)
	s.mailRoots = f.roots
	return s, clock(s, time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC))
}

func testMail(t *testing.T, s *Service, in AlertInput) string {
	t.Helper()
	d := addDestination(t, s, in)
	said, e := s.TestAlert(context.Background(), d.ID)
	testutil.OK(t, e)
	return said
}

func TestMailIsSentOverEachEncryption(t *testing.T) {
	for _, mode := range []string{MailStartTLS, MailTLS, MailPlain} {
		for _, user := range []string{"", "brine"} {
			t.Run(mode+"/"+user, func(t *testing.T) {
				f := newMailServer(t, mode)
				if user != "" {
					f.user, f.password = user, "pass word"
				}
				s, now := mailService(t, f)
				s.cfg.NameAlert = namedBlog
				addDestination(t, s, f.input())
				publish(t, s, deployEvent("evt_1", "failure", "execution_failed"))
				drain(t, s, now)
				messages, rcpts, said := f.got()
				if len(messages) != 1 || !slices.Equal(rcpts[0], []string{"a@example.com", "b@example.org"}) {
					t.Fatal(messages, rcpts, said)
				}
				if slices.Contains(said, "STARTTLS") != (mode == MailStartTLS) || slices.Contains(said, "AUTH") != (user != "") {
					t.Fatal(said)
				}
				m, e := mail.ReadMessage(strings.NewReader(messages[0]))
				testutil.OK(t, e)
				text, page := mailParts(t, m)
				if !strings.Contains(page, "Open the stack") || !strings.Contains(page, `href="https://brine.example.com/stacks/local/blog?tab=history"`) {
					t.Fatal(page)
				}
				if m.Header.Get("Subject") == "" || m.Header.Get("From") != "Brine <brine@example.com>" || m.Header.Get("To") != "<a@example.com>, <b@example.org>" ||
					!strings.HasPrefix(text, "blog on nas: deploy failed. Open the stack's History before retrying.\n\nhttps://brine.example.com/stacks/local/blog?tab=history\n\n--\n") {
					t.Fatalf("%v %q", m.Header, text)
				}
			})
		}
	}
}

// mailParts are the text and the HTML of a message.
func mailParts(t *testing.T, m *mail.Message) (text, page string) {
	t.Helper()
	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	testutil.OK(t, err)
	r := multipart.NewReader(m.Body, params["boundary"])
	read := func(kind string) string {
		p, err := r.NextPart() // decodes quoted-printable itself
		testutil.OK(t, err)
		if !strings.HasPrefix(p.Header.Get("Content-Type"), kind) {
			t.Fatal(p.Header)
		}
		b, err := io.ReadAll(p)
		testutil.OK(t, err)
		return strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	return read("text/plain"), read("text/html")
}

func TestMailFollowsTheAppearanceOfWhoSavedIt(t *testing.T) {
	theme, err := os.ReadFile("../web/static/theme.css")
	testutil.OK(t, err)
	css := string(theme)
	m := message("", []alertLine{{Text: "<b>", state: "Failed", tone: toneErr, who: "<b>"}})
	render := func(look Appearance) string {
		var out bytes.Buffer
		testutil.OK(t, mailTemplate.Execute(&out, mailBody(savedDestination{AlertDestination: AlertDestination{Look: look, Origin: "https://brine.example.com"}}, css, m)))
		return out.String()
	}
	for look, want := range map[Appearance][]string{
		{}:                               {"#fafafa", "#28683c", "prefers-color-scheme: dark", "#000000", "#a8d5ac", "&lt;b&gt;"},
		{Theme: "dark", Accent: "lilac"}: {`content="dark"`, "#000000"},
		{Accent: "lilac"}:                {"#6950a0", "#c5b5e4"},
		{Theme: "x", Accent: "</style>"}: {"prefers-color-scheme: dark"},
	} {
		out := render(look)
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Fatalf("%+v: no %q in %s", look, w, out)
			}
		}
		if strings.Contains(out, "<b>") || look.Theme == "dark" && strings.Contains(out, "#fafafa") {
			t.Fatalf("%+v: %s", look, out)
		}
	}
}

func TestMailNamesAddNoHeaderOrAddress(t *testing.T) {
	f := newMailServer(t, MailTLS)
	s, now := mailService(t, f)
	addDestination(t, s, f.input())
	name := "blog\r\nBcc: evil@example.net\r\n.\r\nRCPT TO:<evil@example.net>\rX-Bare: é"
	e := deployEvent("evt_1", "failure", "execution_failed")
	s.cfg.NameAlert = func(context.Context, Resource, Resource) AlertName { return AlertName{Stack: name, Host: name} }
	publish(t, s, e)
	drain(t, s, now)
	messages, rcpts, _ := f.got()
	if len(messages) != 1 || len(rcpts[0]) != 2 {
		t.Fatal(messages, rcpts)
	}
	m, err := mail.ReadMessage(strings.NewReader(messages[0]))
	testutil.OK(t, err)
	if m.Header.Get("Bcc") != "" || m.Header.Get("X-Bare") != "" || len(m.Header) != 8 {
		t.Fatal(m.Header)
	}
	// The lone dot did not end the message early.
	if body, _ := mailParts(t, m); !strings.Contains(body, "https://brine.example.com/") {
		t.Fatalf("%q", body)
	}
}

func TestMailFailuresAreSaidInFixedWords(t *testing.T) {
	const password = "synthetic-password"
	for name, tc := range map[string]struct {
		mode  string
		setup func(*mailFixture, *Service, *AlertInput)
		want  string
		retry bool
		sent  int
	}{
		"nothing listens":               {MailTLS, func(f *mailFixture, _ *Service, in *AlertInput) { in.Mail.Port = "1" }, "Cannot connect", true, 0},
		"unknown certificate, TLS":      {MailTLS, func(_ *mailFixture, s *Service, _ *AlertInput) { s.mailRoots = nil }, "certificate", true, 0},
		"unknown certificate, STARTTLS": {MailStartTLS, func(_ *mailFixture, s *Service, _ *AlertInput) { s.mailRoots = nil }, "certificate", true, 0},
		"certificate of another name":   {MailTLS, func(_ *mailFixture, _ *Service, in *AlertInput) { in.Address = "localhost" }, "certificate", true, 0},
		"TLS to a plain server":         {MailPlain, func(_ *mailFixture, _ *Service, in *AlertInput) { in.Mail.Encryption = MailTLS }, "No encrypted connection", true, 0},
		"no STARTTLS":                   {MailStartTLS, func(f *mailFixture, _ *Service, _ *AlertInput) { f.noSTARTTLS = true }, "does not offer STARTTLS", false, 0},
		"wrong password":                {MailStartTLS, func(_ *mailFixture, _ *Service, in *AlertInput) { in.Key = password + "x" }, "Sign-in was refused.", false, 0},
		"sign-in not now":               {MailTLS, func(f *mailFixture, _ *Service, _ *AlertInput) { f.answers["AUTH"] = "454 later" }, "Sign-in was refused.", true, 0},
		"sign-in needed":                {MailTLS, func(_ *mailFixture, _ *Service, in *AlertInput) { in.Mail.User, in.Key = "", "" }, "asks for a user name", false, 0},
		"sender":                        {MailTLS, func(f *mailFixture, _ *Service, _ *AlertInput) { f.answers["MAIL"] = "550 " + password }, "The sender was refused.", false, 0},
		"one recipient":                 {MailTLS, func(f *mailFixture, _ *Service, _ *AlertInput) { f.answers["a@example.com"] = "550 who" }, "A recipient was refused.", false, 1},
		"every recipient": {MailTLS, func(f *mailFixture, _ *Service, _ *AlertInput) {
			f.answers["a@example.com"], f.answers["b@example.org"] = "550 who", "550 who"
		}, "A recipient was refused.", false, 0},
		"recipients not now": {MailTLS, func(f *mailFixture, _ *Service, _ *AlertInput) {
			f.answers["a@example.com"], f.answers["b@example.org"] = "450 later", "550 who"
		}, "A recipient was refused.", true, 0},
		"message":         {MailTLS, func(f *mailFixture, _ *Service, _ *AlertInput) { f.answers["END"] = "554 " + password }, "refused the message", false, 0},
		"message not now": {MailTLS, func(f *mailFixture, _ *Service, _ *AlertInput) { f.answers["END"] = "451 later" }, "refused the message", true, 0},
		"private address not allowed": {MailTLS, func(_ *mailFixture, s *Service, in *AlertInput) {
			in.Private, in.Address = false, "mail.example.com"
			s.mailDial = (&deliveryNetwork{lookup: loopback}).dialContext
		}, "say so under Edit", true, 0},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMailServer(t, tc.mode)
			f.user, f.password = "brine", password
			s, _ := mailService(t, f)
			in := f.input()
			f.mu.Lock()
			tc.setup(f, s, &in)
			f.mu.Unlock()
			d := addDestination(t, s, in)
			saved, e := s.alertDestination(context.Background(), d.ID)
			testutil.OK(t, e)
			got := s.sendAlertRequest(context.Background(), saved, message("", []alertLine{{Text: "x"}}))
			if !strings.Contains(got.category, tc.want) || got.retry != tc.retry || strings.Contains(got.category, password) {
				t.Fatalf("%+v", got)
			}
			if messages, _, _ := f.got(); len(messages) != tc.sent {
				t.Fatal(messages)
			}
		})
	}
}

func loopback(context.Context, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
}

func TestEveryStepWithAMailServerIsTimed(t *testing.T) {
	old := mailStep
	mailStep = 100 * time.Millisecond
	t.Cleanup(func() { mailStep = old })
	for _, verb := range []string{"GREETING", "EHLO", "STARTTLS", "AUTH", "MAIL", "RCPT", "DATA"} {
		t.Run(verb, func(t *testing.T) {
			f := newMailServer(t, MailStartTLS)
			f.user, f.password, f.silent = "brine", "synthetic", verb
			s, _ := mailService(t, f)
			began := time.Now()
			if said := testMail(t, s, f.input()); said != "The mail server did not answer in time." || time.Since(began) > 3*time.Second {
				t.Fatal(said, time.Since(began))
			}
		})
	}
}

func TestMailInput(t *testing.T) {
	s := testService(t, 10)
	ctx := context.Background()
	good := func() AlertInput {
		return AlertInput{Kind: AlertEmail, Address: "smtp.example.com", Key: "pass", Kinds: []string{"host"},
			Mail: MailInput{User: "u", From: "brine@example.com", To: "a@example.com"}}
	}
	for name, change := range map[string]func(*AlertInput){
		"no server":             func(in *AlertInput) { in.Address = "" },
		"a URL":                 func(in *AlertInput) { in.Address = "smtp://smtp.example.com" },
		"a port in the server":  func(in *AlertInput) { in.Address = "smtp.example.com:25" },
		"this machine":          func(in *AlertInput) { in.Address = "localhost" },
		"metadata":              func(in *AlertInput) { in.Address, in.Private = "169.254.169.254", true },
		"public, said private":  func(in *AlertInput) { in.Address, in.Private = "8.8.8.8", true },
		"plain far away":        func(in *AlertInput) { in.Mail.Encryption = MailPlain },
		"plain with a password": func(in *AlertInput) { in.Mail.Encryption, in.Address, in.Private = MailPlain, "192.168.1.2", true },
		"plain unsaid":          func(in *AlertInput) { in.Mail.Encryption, in.Address = MailPlain, "127.0.0.1" },
		"encryption":            func(in *AlertInput) { in.Mail.Encryption = "ssl" },
		"port":                  func(in *AlertInput) { in.Mail.Port = "70000" },
		"no sender":             func(in *AlertInput) { in.Mail.From = "" },
		"two senders":           func(in *AlertInput) { in.Mail.From = "a@example.com,b@example.com" },
		"sender with a header":  func(in *AlertInput) { in.Mail.From = "a@example.com\r\nBcc:b@example.com" },
		"no recipient":          func(in *AlertInput) { in.Mail.To = " , " },
		"recipient with a name": func(in *AlertInput) { in.Mail.To = "Eve <e@example.com>" },
		"password without user": func(in *AlertInput) { in.Mail.User = "" },
		"user without password": func(in *AlertInput) { in.Key = "" },
		"a line in a password":  func(in *AlertInput) { in.Key = "a\r\nb" },
	} {
		in := good()
		change(&in)
		if _, e := s.SaveAlertDestination(ctx, in); e == nil {
			t.Error("accepted: " + name)
		}
	}

	relay := good()
	relay.Mail.Encryption, relay.Address, relay.Private, relay.Mail.User, relay.Key = MailPlain, "192.168.1.2", true, "", ""
	if _, e := s.SaveAlertDestination(ctx, relay); e != nil {
		t.Error("a server at home without encryption or sign-in: ", e)
	}

	d, e := s.SaveAlertDestination(ctx, good())
	testutil.OK(t, e)
	if d.Name != "E-mail" || d.Address != "smtp.example.com" || d.Mail.Port != 587 || d.Mail.Encryption != MailStartTLS || d.Mail.PortField() != "" {
		t.Fatalf("%+v %+v", d, d.Mail)
	}
	password := func() string {
		saved, e := s.alertDestination(ctx, d.ID)
		testutil.OK(t, e)
		return saved.secret.Key
	}
	edit := good()
	edit.ID, edit.Key, edit.Address = d.ID, "", ""
	_, e = s.SaveAlertDestination(ctx, edit)
	testutil.OK(t, e)
	if password() != "pass" {
		t.Fatal("the password was not kept")
	}
	for name, change := range map[string]func(*AlertInput){
		"server":     func(in *AlertInput) { in.Address = "other.example.com" },
		"port":       func(in *AlertInput) { in.Mail.Port = "2525" },
		"encryption": func(in *AlertInput) { in.Mail.Encryption = MailTLS },
	} {
		in := edit
		change(&in)
		if _, e := s.SaveAlertDestination(ctx, in); e == nil || password() != "pass" {
			t.Error("the saved password went along to another " + name)
		}
	}
	edit.Mail.User = ""
	_, e = s.SaveAlertDestination(ctx, edit)
	testutil.OK(t, e)
	if password() != "" {
		t.Fatal("a password without a user name stayed")
	}
}
