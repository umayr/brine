// Package settingsfile is Brine's settings as a Pkl file. A setting that the
// file names is read in place of the saved one, and cannot be changed in Brine;
// the saved one is never written over.
package settingsfile

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/umayr/brine/dill/host"
)

//go:embed settings.pkl
var module string

const (
	name = "brine:settings"
	// readerCommand is the argument that makes Brine Pkl's reader of name.
	readerCommand = "read-brine-names"
)

// Pkl runs this program again to read brine:settings. It is answered here and
// not in main, so that a test binary with this package in it answers too.
func init() {
	if len(os.Args) != 2 || os.Args[1] != readerCommand {
		return
	}
	err := host.ServeModules(os.Stdin, os.Stdout, "brine", func(uri string) (string, error) {
		if uri != name {
			return "", fmt.Errorf("Brine has only %s", name)
		}
		return module, nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "reading a brine: name:", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// File is what a settings file names. Every part of the zero File is unnamed,
// and nil where a single setting is.
type File struct {
	Updates        Updates                `json:"updates"`
	Reliability    Reliability            `json:"reliability"`
	Limits         Limits                 `json:"limits"`
	JobSchedules   JobSchedules           `json:"jobSchedules"`
	Git            Git                    `json:"git"`
	Networks       Networks               `json:"networks"`
	Groups         map[string][]string    `json:"groups"`
	Routines       map[string]Routine     `json:"routines"`
	Foundations    []string               `json:"foundations"`
	Alerts         map[string]Alert       `json:"alerts"`
	Destinations   map[string]Destination `json:"destinations"`
	Backup         Backup                 `json:"backup"`
	Agents         Agents                 `json:"agents"`
	Tokens         Tokens                 `json:"tokens"`
	MetricsHistory MetricsHistory         `json:"metricsHistory"`
	Metrics        *bool                  `json:"metrics"`
	Webhooks       *bool                  `json:"webhooks"`
	Console        *bool                  `json:"console"`
	GitAccess      *bool                  `json:"gitAccess"`
	Warnings       Warnings               `json:"warnings"`
	SignIn         SignIn                 `json:"signIn"`

	// Path is the file that was read, "" without one.
	Path string `json:"-"`
	// Options are the command-line options that the file names, each with
	// whether the command line gave it too, and so wins.
	Options map[string]bool `json:"-"`
	source  string
}

type Warnings struct {
	NoBackup       *bool `json:"noBackup"`
	ChangedOutside *bool `json:"changedOutside"`
	DiskFull       *bool `json:"diskFull"`
	TriggerExpired *bool `json:"triggerExpired"`
	NotNow         *bool `json:"notNow"`
}

type Updates struct {
	Check         *bool `json:"check"`
	WaitDays      *int  `json:"waitDays"`
	UpgradeAgents *bool `json:"upgradeAgents"`
}

type Reliability struct {
	StartWhenStorageIsBack *bool    `json:"startWhenStorageIsBack"`
	AlertAfter             *Seconds `json:"alertAfter"`
	RestartUnhealthy       *bool    `json:"restartUnhealthy"`
	UnhealthyFor           *Seconds `json:"unhealthyFor"`
	Tries                  *int     `json:"tries"`
}

type JobSchedules struct {
	TimeZone *string `json:"timeZone"`
}

type Limits struct {
	MemoryPercent *int `json:"memoryPercent"`
	Processes     *int `json:"processes"`
	LogSizeMiB    *int `json:"logSizeMiB"`
	LogFiles      *int `json:"logFiles"`
	FreeDiskGiB   *int `json:"freeDiskGiB"`
}

type Git struct {
	PollInterval   *Seconds  `json:"pollInterval"`
	Submodules     *bool     `json:"submodules"`
	SubmoduleHosts *[]string `json:"submoduleHosts"`
}

type Networks struct {
	Range *string `json:"range"`
}

type Routine struct {
	Schedule *Schedule `json:"schedule"`
	Steps    []Step    `json:"steps"`
}

// Schedule is when a routine starts by itself; without a Day it is daily, and
// without a Zone in that of job schedules.
type Schedule struct {
	At   string `json:"at"`
	Day  string `json:"day"`
	Zone string `json:"zone"`
}

// Step is one action on stacks, each "host/name" or, of Job, "host/name/job".
// One of the actions is named.
type Step struct {
	Deploy    []string `json:"deploy"`
	Update    []string `json:"update"`
	Restart   []string `json:"restart"`
	Stop      []string `json:"stop"`
	Start     []string `json:"start"`
	Backup    []string `json:"backup"`
	Job       []string `json:"job"`
	OnFailure string   `json:"onFailure"`
}

// Lists are the step's actions, by their names in routines.Actions' order.
func (s *Step) Lists() []*[]string {
	return []*[]string{&s.Deploy, &s.Update, &s.Restart, &s.Stop, &s.Start, &s.Backup, &s.Job}
}

type Alert struct {
	Kind           string    `json:"kind"`
	Address        string    `json:"address"`
	Private        bool      `json:"private"`
	TellMeWhen     *[]string `json:"tellMeWhen"`
	TokenFile      string    `json:"tokenFile"`
	UserKeyFile    string    `json:"userKeyFile"`
	WebhookURLFile string    `json:"webhookUrlFile"`
	Server         string    `json:"server"`
	Port           int       `json:"port"`
	Encryption     string    `json:"encryption"`
	User           string    `json:"user"`
	PasswordFile   string    `json:"passwordFile"`
	From           string    `json:"from"`
	To             []string  `json:"to"`
}

type Destination struct {
	Kind          string                     `json:"kind"`
	Address       string                     `json:"address"`
	Keep          int                        `json:"keep"`
	ReadBackEvery Seconds                    `json:"readBackEvery"`
	Secret        SecretReference            `json:"secret"`
	Variables     map[string]SecretReference `json:"variables"`
}

type SecretReference struct {
	Connection string `json:"connection"`
	Path       string `json:"path"`
	Key        string `json:"key"`
	Version    uint64 `json:"version"`
}

type Backup struct {
	Enabled *bool    `json:"enabled"`
	Folder  *string  `json:"folder"`
	Every   *Seconds `json:"every"`
	Keep    *int     `json:"keep"`
}

type Agents struct {
	Enabled *bool     `json:"enabled"`
	Tools   *[]string `json:"tools"`
}

type Tokens struct {
	EndAfter *Seconds `json:"endAfter"`
}

type MetricsHistory struct {
	Enabled *bool    `json:"enabled"`
	Keep    *Seconds `json:"keep"`
}

type SignIn struct {
	PublicURL        *string `json:"publicUrl"`
	Issuer           *string `json:"issuer"`
	ClientID         *string `json:"clientId"`
	ClientSecretFile *string `json:"clientSecretFile"`
	OwnerGroup       *string `json:"ownerGroup"`
	DeployerGroup    *string `json:"deployerGroup"`
	ViewerGroup      *string `json:"viewerGroup"`
	GroupsClaim      *string `json:"groupsClaim"`
}

// Seconds is a duration as the file's JSON has it.
type Seconds float64

func (s Seconds) Duration() time.Duration { return time.Duration(float64(s) * float64(time.Second)) }

// Days is the duration in whole days.
func (s Seconds) Days() int { return int(s.Duration() / (24 * time.Hour)) }

// Minutes is the duration in whole minutes.
func (s Seconds) Minutes() int { return int(s.Duration() / time.Minute) }

var amends = regexp.MustCompile(`(?m)^[ \t]*amends[ \t]+"` + name + `"`)

// Load reads the file at path with the Pkl program pkl. It asks nothing of the
// network, and nothing of the environment. A file that cannot be read, or says
// something wrong, is an error: it is never taken for no settings.
func Load(ctx context.Context, pkl, path string) (*File, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("settings file: %w", err)
	}
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the settings file cannot be read: %w", err)
	}
	if !amends.Match(source) {
		return nil, fmt.Errorf("%s is not a settings file: it has no line amends %q", path, name)
	}
	self, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("this program's own path: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var out, report bytes.Buffer
	cmd := exec.CommandContext(ctx, pkl, "eval",
		"--external-module-reader=brine='"+strings.ReplaceAll(self, "'", `'\''`)+"' "+readerCommand,
		"--allowed-modules=brine:,file:,pkl:", "--allowed-resources=prop:",
		"--settings", "pkl:settings", "--no-project", "--omit-project-settings", "--no-cache", "--color=never", path)
	cmd.Env = []string{} // never nil, which would pass this process's own
	cmd.Stdout, cmd.Stderr, cmd.WaitDelay = &out, &report, time.Second
	if err := cmd.Run(); err != nil {
		if report.Len() == 0 || ctx.Err() != nil {
			return nil, fmt.Errorf("the settings file could not be evaluated: %w", err)
		}
		return nil, mistake(path, report.String())
	}
	f := &File{Path: path, source: string(source)}
	decoder := json.NewDecoder(&out)
	decoder.DisallowUnknownFields()
	if decoder.Decode(f) != nil {
		return nil, fmt.Errorf("%s does not give settings: leave its output as %s has it", path, name)
	}
	return f, nil
}

// mistake is Pkl's report as the file, the line and the first sentence of what
// is wrong. The rest quotes the file, where someone may have typed a secret.
func mistake(path, report string) error {
	what := ""
	for line := range strings.Lines(report) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "––") {
			what = line
			break
		}
	}
	at := path
	if m := regexp.MustCompile(regexp.QuoteMeta(filepath.Base(path)) + `[^)\n]*, line (\d+)\)`).FindStringSubmatch(report); m != nil {
		at += ", line " + m[1]
	}
	return fmt.Errorf("%s: %s", at, what)
}

// Mistake is err about one entry of a section, such as alerts and phone, with
// the line of the file where the entry begins.
func (f *File) Mistake(section, entry string, err error) error {
	at, within := f.Path, false
	for i, line := range strings.Split(f.source, "\n") {
		within = within || strings.HasPrefix(strings.TrimSpace(line), section)
		if within && strings.Contains(line, `["`+entry+`"]`) {
			at += ", line " + strconv.Itoa(i+1)
			break
		}
	}
	return fmt.Errorf("%s: %s[%q]: %w", at, section, entry, err)
}

// HasDestination says that the file has the destination for stacks of name.
func (f *File) HasDestination(name string) bool {
	_, ok := f.Destinations[name]
	return ok
}

// ErrSet refuses a change to what the file sets.
var ErrSet = errors.New("set by the settings file: change it there")

// Or is what the file names, or else saved.
func Or[T any](file *T, saved T) T {
	if file != nil {
		return *file
	}
	return saved
}
