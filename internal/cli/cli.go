// Package cli is brinectl, Brine's command-line tool. It asks a running Brine
// over its API, has the user's git clone, fetch and push a stack's files, and
// holds no state but that Brine's address and a token. It imports nothing else
// of Brine: see the test in cmd/brinectl.
package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The exit codes, a contract with scripts.
const (
	exitDone      = 0
	exitFailed    = 1
	exitUse       = 2
	exitRefused   = 3
	exitUnknown   = 4 // it may or may not have been done, or could not be told
	exitNothing   = 5 // plan: there is nothing to change
	exitAttention = 6 // attention: something needs a person
)

var outcomes = map[int]string{exitFailed: "failure", exitUse: "wrong_use", exitRefused: "refused", exitUnknown: "unknown"}

// Env is what a command reads and writes besides its arguments.
type Env struct {
	Getenv  func(string) string
	Home    string
	Version string
	// Dir is the folder the command is run in, "" for the process's own.
	Dir      string
	In       io.Reader
	Out, Err io.Writer
	// Terminal says that In is a person's terminal, where a question can be
	// asked, and Secret reads a line from it without showing it.
	Terminal bool
	Secret   func(context.Context) (string, error)
	// Browse opens an address in the browser. It is nil where there is none to
	// open.
	Browse func(address string) error
	// Self is the path of brinectl, which Git runs for the token, "" where it is
	// not known. Environ is git's environment, nil for the process's own.
	Self    string
	Environ []string
}

// failure is how a command ends when it does not succeed.
type failure struct {
	code int
	text string
}

func (f *failure) Error() string { return f.text }

func wrongUse(format string, args ...any) error {
	return &failure{exitUse, fmt.Sprintf(format, args...)}
}

// call is one command as it was given.
type call struct {
	Env
	*client
	// args are those after the stack.
	args []string

	json, insecure  bool
	follow, wait    bool
	noRollback      bool
	yes, all        bool
	to, message     string
	timeout         time.Duration
	tail            int
	stack, id, verb string
	job, jobRun     string

	// anyway are the services --stop-anyway names, and asked those that said not
	// now to a request Brine refused.
	anyway []string
	asked  []notNow
}

// Whether a command is of a stack. One that is may leave it out in the folder of
// a clone of it: see folderStack.
type takes int

const (
	noStack takes = iota
	oneStack
	// stackOrAll is of one stack where one is meant, and else of all, or what
	// the command says it is of.
	stackOrAll
)

type command struct {
	name, args, does string
	stack            takes
	// least and most are how many arguments it takes besides the stack.
	least, most int
	// local asks no Brine with the saved login.
	local bool
	// hidden is run by a program and not by a person, and not listed.
	hidden bool
	flags  func(*flag.FlagSet, *call)
	run    func(context.Context, *call) (code int, err error)
}

func waits(f *flag.FlagSet, c *call) {
	f.BoolVar(&c.wait, "wait", true, "follow it to its end; --wait=false returns once it is sent")
	limits(f, c)
}

func limits(f *flag.FlagSet, c *call) {
	f.DurationVar(&c.timeout, "timeout", 30*time.Minute, "how long to wait for the end")
}

// anyway adds --stop-anyway to a command that stops something.
func anyway(f *flag.FlagSet, c *call) {
	f.Func("stop-anyway", "stop these services though they say not now, as game,web", func(names string) error {
		c.anyway = append(c.anyway, strings.Split(names, ",")...)
		return nil
	})
}

// body is that of a request that stops something: its fields and what
// --stop-anyway names, or nothing.
func (c *call) body(fields map[string]any) any {
	if len(c.anyway) > 0 {
		if fields == nil {
			fields = map[string]any{}
		}
		fields["stop_anyway"] = c.anyway
	}
	if fields == nil {
		return nil
	}
	return fields
}

var commands = []command{
	{name: "login", args: "[ADDRESS]", most: 1, local: true, run: login,
		does: "save the address of Brine and a token; asks for the token, or reads it from stdin"},
	{name: "logout", local: true, run: logout, does: "remove the saved address and token"},
	{name: "git-credential", args: "OPERATION", least: 1, most: 1, local: true, hidden: true, run: gitCredential, does: "give Git the token, as its credential helper"},

	{name: "clone", args: "[FOLDER]", most: 1, run: clone, flags: limits, does: "clone the stacks into FOLDER, or bring a folder of them forward"},
	{name: "diff", args: "[STACK]", stack: stackOrAll, run: diff, flags: limits, does: "show what a deploy of the files in a stack's folder would change"},
	{name: "deploy", args: "[STACK]", stack: stackOrAll, run: deploy, does: "push a stack's folder, then plan, ask and apply", flags: func(f *flag.FlagSet, c *call) {
		limits(f, c)
		anyway(f, c)
		f.StringVar(&c.message, "m", "", "commit every change in the folder with this message first")
		f.BoolVar(&c.yes, "yes", false, "do not ask")
	}},

	{name: "attention", run: attention, does: "show what needs attention; exit code 6 when something does"},
	{name: "stacks", run: stacks, does: "list the stacks"},
	{name: "status", args: "[STACK]", stack: oneStack, run: status, does: "show a stack's containers and its last request"},
	{name: "history", args: "[STACK]", stack: oneStack, run: history, does: "show a stack's last 20 requests, newest first"},
	{name: "updates", args: "[STACK]", stack: stackOrAll, run: updates, does: "show which images have something newer", flags: func(f *flag.FlagSet, c *call) {
		f.BoolVar(&c.all, "all", false, "every stack, also in the folder of one")
	}},
	{name: "logs", args: "[STACK] [SERVICE]", stack: oneStack, most: 1, run: logs, does: "print logs", flags: func(f *flag.FlagSet, c *call) {
		f.BoolVar(&c.follow, "follow", false, "go on printing what is written")
		f.IntVar(&c.tail, "tail", 100, "how many of the last lines of each container")
	}},
	{name: "open", args: "[STACK]", stack: oneStack, run: open, does: "open the stack's page in the browser"},

	{name: "plan", args: "[STACK]", stack: oneStack, run: plan, flags: limits, does: "show what a deploy would change, and the ID to apply it by"},
	{name: "apply", args: "[STACK] PLAN-ID", stack: oneStack, least: 1, most: 1, run: apply, does: "apply the stack's latest plan", flags: func(f *flag.FlagSet, c *call) {
		waits(f, c)
		anyway(f, c)
	}},
	{name: "update", args: "[STACK]", stack: oneStack, run: update, does: "pull newer images and deploy them", flags: func(f *flag.FlagSet, c *call) {
		waits(f, c)
		anyway(f, c)
		f.BoolVar(&c.noRollback, "no-rollback", false, "leave a failed update as it is; needed where the host cannot roll back")
	}},
	{name: "goback", args: "[STACK]", stack: oneStack, run: goBack, does: "deploy the earlier version again, after asking", flags: func(f *flag.FlagSet, c *call) {
		limits(f, c)
		anyway(f, c)
		f.StringVar(&c.to, "to", "", "the request of the deploy to go back to, as history shows it")
		f.BoolVar(&c.yes, "yes", false, "do not ask")
	}},
	{name: "restart", args: "[STACK]", stack: oneStack, run: lifecycle, flags: func(f *flag.FlagSet, c *call) {
		limits(f, c)
		anyway(f, c)
	}, does: "restart a stack"},
	{name: "stop", args: "[STACK]", stack: oneStack, run: lifecycle, flags: func(f *flag.FlagSet, c *call) {
		limits(f, c)
		anyway(f, c)
	}, does: "stop a stack"},
	{name: "start", args: "[STACK]", stack: oneStack, run: lifecycle, flags: limits, does: "start a stopped stack"},

	{name: "jobs", args: "[STACK]", stack: oneStack, run: jobs, does: "list a stack's jobs, and when its data is saved"},
	{name: "job run", args: "[STACK] JOB", stack: oneStack, least: 1, most: 1, run: runJob, does: "start a job as it was last deployed", flags: func(f *flag.FlagSet, c *call) {
		f.BoolVar(&c.wait, "wait", false, "follow the run to its end")
		limits(f, c)
	}},
	{name: "job log", args: "[STACK] JOB [RUN]", stack: oneStack, least: 1, most: 2, run: jobLog, does: "print what a job's latest run wrote, or that run's"},
	{name: "backup", args: "[STACK]", stack: oneStack, run: backup, flags: func(f *flag.FlagSet, c *call) {
		waits(f, c)
		anyway(f, c)
	}, does: "back the stack up now"},
	{name: "snapshots", args: "[STACK]", stack: oneStack, run: snapshots, does: "list a stack's saved data"},

	{name: "routines", run: listRoutines, does: "list the routines over several stacks"},
	{name: "run", args: "NAME", least: 1, most: 1, run: runRoutine, does: "plan a routine, ask, and follow it to its end", flags: func(f *flag.FlagSet, c *call) {
		f.DurationVar(&c.timeout, "timeout", 2*time.Hour, "how long to wait for the end")
		f.BoolVar(&c.yes, "yes", false, "do not ask")
	}},
	{name: "answer", args: "NAME again|skip|stop", least: 2, most: 2, run: answerRoutine, does: "answer a routine that waits for you", flags: func(f *flag.FlagSet, c *call) {
		f.DurationVar(&c.timeout, "timeout", 2*time.Hour, "how long to wait for the end")
	}},

	{name: "version", local: true, run: version, does: "print the version"},
}

var (
	requestID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	runID     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	jobName   = regexp.MustCompile(`^[A-Za-z0-9_.-]*[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)
	// hostName is a host as a stack's address names it: no dots alone, which
	// would leave the path.
	hostName  = regexp.MustCompile(`^[A-Za-z0-9_.-]*[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)
	stackName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
)

// isStack reports whether s is a stack as an address names it, host/name.
func isStack(s string) bool {
	host, name, ok := strings.Cut(s, "/")
	return ok && hostName.MatchString(host) && stackName.MatchString(name)
}

func usage(w io.Writer) {
	fmt.Fprint(w, "Usage: brinectl COMMAND [flags]\n\n")
	for _, c := range commands {
		if c.hidden {
			continue
		}
		fmt.Fprintf(w, "  %-26s %s\n", strings.TrimSpace(c.name+" "+c.args), c.does)
	}
	fmt.Fprintf(w, `
STACK is host/name, as "brinectl stacks" lists it; "local" is Brine's own machine.
In a folder whose Git origin is Brine's address of a stack, it can be left out.
clone, diff and a push of deploy need git, and access with Git turned on in Brine.

Every command takes --json and --insecure-http; "brinectl COMMAND --help" lists the rest.
The address and token come from BRINE_URL and BRINE_TOKEN_FILE (or BRINE_TOKEN),
or from ~/%s, which "brinectl login" writes.

Exit codes: 0 done, 1 failed, 2 wrong use, 3 refused, 4 unknown,
5 nothing to change (plan, diff), 6 something needs attention (attention).
clone fails when a stack could not be cloned or brought forward.
`, configFile)
}

// named finds the command that args begin with, and what follows it.
func named(args []string) (command, []string, bool) {
	for _, c := range commands {
		words := strings.Fields(c.name)
		if len(args) >= len(words) && slices.Equal(args[:len(words)], words) {
			return c, args[len(words):], true
		}
	}
	return command{}, nil, false
}

// Run does one command and returns the exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if len(args) == 0 {
		usage(env.Err)
		return exitUse
	}
	switch args[0] {
	case "help", "-h", "-help", "--help":
		usage(env.Out)
		return exitDone
	case "-version", "--version":
		args = append([]string{"version"}, args[1:]...)
	}
	cmd, rest, ok := named(args)
	if !ok {
		if args[0] == "job" {
			fmt.Fprint(env.Err, "error: use: brinectl job run [STACK] JOB, or brinectl job log [STACK] JOB [RUN]\n")
			return exitUse
		}
		fmt.Fprintf(env.Err, "error: unknown command %q\n\n", safe(args[0]))
		usage(env.Err)
		return exitUse
	}
	c := &call{Env: env, verb: cmd.name}
	code, err := c.start(ctx, cmd, rest)
	if errors.Is(err, flag.ErrHelp) {
		return exitDone
	}
	if err != nil {
		var f *failure
		if !errors.As(err, &f) {
			f = &failure{exitFailed, err.Error()}
		}
		code = f.code
		if c.json {
			// On one line, as logs print.
			if data, err := encode(change{Stack: c.stack, Action: c.verb, Job: c.job, Run: c.jobRun, RequestID: c.id, Outcome: outcomes[f.code], Error: f.text, details: details{Asked: c.asked}}, ""); err == nil {
				_, _ = env.Out.Write(data)
			}
		} else {
			for _, app := range c.asked {
				fmt.Fprintln(env.Err, safe(app.line()))
			}
			fmt.Fprintf(env.Err, "error: %s\n", safe(f.text))
		}
	}
	if note := c.otherRelease(); note != "" && code != exitDone {
		fmt.Fprintln(env.Err, safe(note))
	}
	return code
}

// otherRelease says that Brine is of another release, when it did not have an
// address that was asked for.
func (c *call) otherRelease() string {
	if c.client == nil {
		return ""
	}
	said := c.missed.Load()
	switch {
	case said == nil || *said == c.Version:
		return ""
	case *said == "":
		return fmt.Sprintf("brinectl is %s, and %s does not say which release it is: use the brinectl of Brine's own release.", c.Version, c.host)
	}
	return fmt.Sprintf("brinectl is %s and %s is %s: use the brinectl of Brine's own release.", c.Version, c.host, *said)
}

func (c *call) start(ctx context.Context, cmd command, args []string) (int, error) {
	set := flag.NewFlagSet("brinectl "+cmd.name, flag.ContinueOnError)
	set.SetOutput(io.Discard)
	set.BoolVar(&c.json, "json", false, "print JSON")
	set.BoolVar(&c.insecure, "insecure-http", false, "allow http to another machine, which shows the token to the network")
	if cmd.flags != nil {
		cmd.flags(set, c)
	}
	// Flags may stand before, between and after the arguments.
	var given []string
	for {
		if err := set.Parse(args); errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(c.Out, "Usage: brinectl %s [flags]\n\n%s.\n\n", strings.TrimSpace(cmd.name+" "+cmd.args), strings.ToUpper(cmd.does[:1])+cmd.does[1:])
			set.SetOutput(c.Out)
			set.PrintDefaults()
			return 0, err
		} else if err != nil {
			return 0, wrongUse("%v", err)
		}
		if set.NArg() == 0 {
			break
		}
		given, args = append(given, set.Arg(0)), set.Args()[1:]
	}
	// A stack has a slash, which tells it from the arguments that may follow.
	if cmd.stack != noStack && len(given) > 0 && (cmd.most == 0 || strings.Contains(given[0], "/")) {
		c.stack, given = given[0], given[1:]
		if !isStack(c.stack) {
			return 0, wrongUse("%q is not a stack: write host/name, as brinectl stacks lists it", c.stack)
		}
	}
	c.args = given
	if len(c.args) < cmd.least || len(c.args) > cmd.most {
		return 0, wrongUse("use: brinectl %s", strings.TrimSpace(cmd.name+" "+cmd.args))
	}
	if c.all && c.stack != "" {
		return 0, wrongUse("name a stack or give --all, not both")
	}
	if c.timeout < 0 || c.tail < 0 {
		return 0, wrongUse("--timeout and --tail cannot be negative")
	}
	if !cmd.local {
		var err error
		if c.client, err = newClient(c.Env, c.insecure); err != nil {
			return 0, err
		}
		if cmd.stack != noStack && c.stack == "" && !c.all {
			c.stack = c.folderStack(ctx)
			if c.stack == "" && cmd.stack == oneStack {
				return 0, wrongUse("name the stack as host/name, as brinectl stacks lists it: this folder's Git origin is not a stack of %s", c.host)
			}
		}
	}
	if c.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.timeout)
		defer cancel()
	}
	return cmd.run(ctx, c)
}

// print writes a result: v with --json, or else what text writes.
func (c *call) print(v any, text func(w io.Writer)) {
	if !c.json {
		text(c.Out)
		return
	}
	data, err := encode(v, "  ")
	if err != nil {
		fmt.Fprintln(c.Err, "error:", err)
		return
	}
	_, _ = c.Out.Write(data)
}

// line reads one line of what is typed or sent in, and takes nothing after it.
func (c *call) line(ctx context.Context) (string, error) {
	type read struct {
		text string
		err  error
	}
	got := make(chan read, 1)
	go func() {
		var text []byte
		for one := make([]byte, 1); c.In != nil && len(text) < 4<<10; {
			n, err := c.In.Read(one)
			if n > 0 && one[0] == '\n' {
				break
			}
			text = append(text, one[:n]...)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				got <- read{err: err}
				return
			}
		}
		got <- read{text: strings.TrimSpace(string(text))}
	}()
	select {
	case r := <-got:
		return r.text, r.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// reading turns the error of a read, which changes nothing, into its exit code.
func reading(err error) error {
	var said *answerError
	if errors.As(err, &said) && said.status/100 == 4 {
		return &failure{exitRefused, said.text}
	}
	return err
}

// changing turns the error of a request that changes something into its exit
// code. Only Brine's own refusal, or a request that never left, says that
// nothing was done.
func (c *call) changing(err error) error {
	var said *answerError
	var link *linkError
	switch {
	case errors.As(err, &said) && (said.status/100 == 4 && said.status != 408 || said.brine && (said.status == 408 || said.status == 503)):
		c.asked = said.asked
		return &failure{exitRefused, said.text}
	case errors.As(err, &said) && said.status/100 == 3:
		return &failure{exitFailed, said.text}
	case errors.As(err, &link) && !link.sent:
		return &failure{exitFailed, link.text + ". Nothing was sent"}
	}
	return c.unknown(err.Error())
}

func (c *call) unknown(why string) error {
	return &failure{exitUnknown, fmt.Sprintf("%s. Whether the %s was done is unknown; it is not sent again. Look with: %s", strings.TrimSuffix(why, "."), c.what(), c.look())}
}

// what names what the command does.
func (c *call) what() string {
	if c.verb == "run" || c.verb == "answer" {
		return "routine"
	}
	if c.job != "" && c.verb == "job run" {
		return "job " + c.job
	}
	return c.verb
}

// look is the command that shows what became of this one.
func (c *call) look() string {
	if c.verb == "run" || c.verb == "answer" {
		return "brinectl routines"
	}
	if c.job != "" {
		return "brinectl jobs " + c.stack
	}
	return "brinectl status " + c.stack
}
