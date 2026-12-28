// Package cli is Brine's command line. It asks a running Brine over its API and
// holds no state of its own.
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

	"github.com/umayr/brine/internal/store"
)

// The exit codes. docs/command-line.md documents them.
const (
	exitDone    = 0
	exitFailed  = 1
	exitUse     = 2
	exitRefused = 3
	exitUnknown = 4 // it may or may not have been done
	exitNothing = 5 // plan: there is nothing to change
)

var outcomes = map[int]string{exitFailed: "failure", exitUse: "wrong_use", exitRefused: "refused", exitUnknown: "unknown"}

// Env is what a command reads and writes besides its arguments.
type Env struct {
	Getenv   func(string) string
	Home     string
	Version  string
	Out, Err io.Writer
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
	args []string

	json, insecure  bool
	follow, wait    bool
	noRollback      bool
	timeout         time.Duration
	tail            int
	stack, id, verb string
}

type command struct {
	name, args, does string
	most             int // arguments it takes at most; needed are those not in [brackets]
	flags            func(*flag.FlagSet, *call)
	run              func(context.Context, *call) (code int, err error)
}

func waits(f *flag.FlagSet, c *call) {
	f.BoolVar(&c.wait, "wait", true, "follow it to its end; --wait=false returns once it is sent")
	limits(f, c)
}

func limits(f *flag.FlagSet, c *call) {
	f.DurationVar(&c.timeout, "timeout", 30*time.Minute, "how long to wait for the end")
}

var commands = []command{
	{name: "stacks", does: "list the stacks", run: stacks},
	{name: "status", args: "STACK", most: 1, does: "show a stack's containers and its last request", run: status},
	{name: "plan", args: "STACK", most: 1, does: "show what a deploy would change, and the ID to apply it by", run: plan, flags: limits},
	{name: "apply", args: "STACK PLAN-ID", most: 2, does: "apply the stack's latest plan", run: apply, flags: waits},
	{name: "update", args: "STACK", most: 1, does: "pull newer images and deploy them", run: update, flags: func(f *flag.FlagSet, c *call) {
		waits(f, c)
		f.BoolVar(&c.noRollback, "no-rollback", false, "leave a failed update as it is; needed where the host cannot roll back")
	}},
	{name: "logs", args: "STACK [SERVICE]", most: 2, does: "print logs", run: logs, flags: func(f *flag.FlagSet, c *call) {
		f.BoolVar(&c.follow, "follow", false, "go on printing what is written")
		f.IntVar(&c.tail, "tail", 100, "how many of the last lines of each container")
	}},
	{name: "restart", args: "STACK", most: 1, does: "restart a stack", run: lifecycle, flags: limits},
	{name: "stop", args: "STACK", most: 1, does: "stop a stack", run: lifecycle, flags: limits},
	{name: "start", args: "STACK", most: 1, does: "start a stopped stack", run: lifecycle, flags: limits},
	{name: "runs", does: "list the saved runs over several stacks", run: listRuns},
	{name: "run", args: "ID", most: 1, does: "show a saved run and how it last went", run: showRun},
}

var (
	requestID = regexp.MustCompile(`^[0-9a-f]{32}$`)
	runID     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	// hostName is a host as a stack's address names it: no dots alone, which
	// would leave the path.
	hostName = regexp.MustCompile(`^[A-Za-z0-9_.-]*[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)
)

func usage(w io.Writer) {
	fmt.Fprint(w, "Usage: brine COMMAND [flags]\n\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-22s %s\n", strings.TrimSpace(c.name+" "+c.args), c.does)
	}
	fmt.Fprintf(w, `
STACK is host/name, as "brine stacks" lists it; "local" is Brine's own machine.
Every command takes --json and --insecure-http; "brine COMMAND --help" lists the rest.
The address and token come from BRINE_URL and BRINE_TOKEN_FILE (or BRINE_TOKEN),
or from ~/%s.

Without a command, "brine" with flags starts the server; see "brine --help".
`, configFile)
}

// Run does one command and returns the exit code.
func Run(ctx context.Context, args []string, env Env) int {
	if args[0] == "help" {
		usage(env.Out)
		return exitDone
	}
	at := slices.IndexFunc(commands, func(c command) bool { return c.name == args[0] })
	if at < 0 {
		fmt.Fprintf(env.Err, "error: unknown command %q\n\n", args[0])
		usage(env.Err)
		return exitUse
	}
	c := &call{Env: env, verb: args[0]}
	code, err := c.start(ctx, commands[at], args[1:])
	if errors.Is(err, flag.ErrHelp) {
		return exitDone
	}
	if err == nil {
		return code
	}
	var f *failure
	if !errors.As(err, &f) {
		f = &failure{exitFailed, err.Error()}
	}
	if c.json {
		// On one line, as logs print.
		if data, err := encode(change{Stack: c.stack, Action: c.verb, RequestID: c.id, Outcome: outcomes[f.code], Error: f.text}, ""); err == nil {
			_, _ = env.Out.Write(data)
		}
	} else {
		fmt.Fprintf(env.Err, "error: %s\n", safe(f.text))
	}
	return f.code
}

func (c *call) start(ctx context.Context, cmd command, args []string) (int, error) {
	set := flag.NewFlagSet("brine "+cmd.name, flag.ContinueOnError)
	set.SetOutput(io.Discard)
	set.BoolVar(&c.json, "json", false, "print JSON")
	set.BoolVar(&c.insecure, "insecure-http", false, "allow http to another machine, which shows the token to the network")
	if cmd.flags != nil {
		cmd.flags(set, c)
	}
	// Flags may stand before, between and after the arguments.
	for {
		if err := set.Parse(args); errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(c.Out, "Usage: brine %s [flags]\n\n%s.\n\n", strings.TrimSpace(cmd.name+" "+cmd.args), strings.ToUpper(cmd.does[:1])+cmd.does[1:])
			set.SetOutput(c.Out)
			set.PrintDefaults()
			return 0, err
		} else if err != nil {
			return 0, wrongUse("%v", err)
		}
		if set.NArg() == 0 {
			break
		}
		c.args, args = append(c.args, set.Arg(0)), set.Args()[1:]
	}
	need := len(strings.Fields(cmd.args)) - strings.Count(cmd.args, "[")
	if len(c.args) < need || len(c.args) > cmd.most {
		return 0, wrongUse("use: brine %s", strings.TrimSpace(cmd.name+" "+cmd.args))
	}
	if strings.HasPrefix(cmd.args, "STACK") {
		c.stack = c.args[0]
		if host, name, ok := strings.Cut(c.stack, "/"); !ok || !hostName.MatchString(host) || store.ValidateStackName(name) != nil {
			return 0, wrongUse("%q is not a stack: write host/name, as brine stacks lists it", c.stack)
		}
	}
	if c.timeout < 0 || c.tail < 0 {
		return 0, wrongUse("--timeout and --tail cannot be negative")
	}
	var err error
	if c.client, err = newClient(c.Env, c.insecure); err != nil {
		return 0, err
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
		return &failure{exitRefused, said.text}
	case errors.As(err, &said) && said.status/100 == 3:
		return &failure{exitFailed, said.text}
	case errors.As(err, &link) && !link.sent:
		return &failure{exitFailed, link.text + ". Nothing was sent"}
	}
	return c.unknown(err.Error())
}

func (c *call) unknown(why string) error {
	return &failure{exitUnknown, fmt.Sprintf("%s. Whether the %s was done is unknown; it is not sent again. Look with: brine status %s", why, c.verb, c.stack)}
}
