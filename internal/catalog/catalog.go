// Package catalog reads app folders: compose.pkl, a recipe Dill can deploy by
// itself, and app.json, which names the app and the inputs of its form. An
// input is bound to a variable or a secret the recipe reads, so a form never
// rewrites Pkl. No recipe is evaluated to read a catalog.
//
// The texts of another's catalog are untrusted: they are bounded here and shown
// only as text.
package catalog

import (
	"bytes"
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/pkl"
	"github.com/umayr/brine/internal/secretfiles"
)

// Format is the version of app.json this Brine reads.
const Format = 1

// The files of an app's folder.
const (
	RecipeFile = "compose.pkl"
	metaFile   = "app.json"
)

// EngineVariable is given to every app's recipe: the engine of the host the
// stack is made for. No input names it.
const EngineVariable = "ENGINE"

// The types of an input.
const (
	TypeText    = "text"
	TypeNumber  = "number"
	TypePort    = "port"
	TypeFolder  = "folder"
	TypeAddress = "address"
	TypeChoice  = "choice"
	TypeYesNo   = "yesno"
	TypeSecret  = "secret"
)

const (
	maxMeta   = 16 << 10
	maxRecipe = 128 << 10
	maxInputs = 30
	maxName   = 80
	maxAbout  = 200
	maxValue  = 1024
)

// Input is one field of an app's form.
type Input struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Type     string `json:"type"`
	Variable string `json:"variable,omitempty"`
	Secret   string `json:"secret,omitempty"`
	Default  string `json:"default,omitempty"`
	Required bool   `json:"required"`
	// Choices are the values of a choice.
	Choices []string `json:"choices,omitempty"`
	// Generate lets Brine make up a secret that is left empty.
	Generate bool `json:"generate,omitempty"`
}

// App is one app of a catalog.
type App struct {
	// ID is the app's folder.
	ID     string `json:"id"`
	Format int    `json:"format"`
	Name   string `json:"name"`
	About  string `json:"about"`
	// Icon names one of Brine's own icons. It is only looked up, never fetched;
	// an app with none, or one Brine does not have, shows its first letter.
	Icon    string  `json:"icon,omitempty"`
	Website string  `json:"website,omitempty"`
	Inputs  []Input `json:"inputs"`
	Recipe  string  `json:"-"`
}

// Broken is a folder that is meant to be an app and cannot be offered.
type Broken struct{ ID, Why string }

//go:embed apps
var builtinFiles embed.FS

var builtin = func() []App {
	root, err := fs.Sub(builtinFiles, "apps")
	if err != nil {
		panic(err)
	}
	apps, broken, err := Read(root)
	if err != nil || len(broken) > 0 {
		panic(fmt.Sprintf("built-in catalog: %v %v", err, broken))
	}
	return apps
}()

// Builtin is the catalog built into Brine, by name.
func Builtin() []App { return builtin }

var folderName = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// MaxApps bounds the apps of one catalog.
const MaxApps = 100

// Read reads every folder of root that holds an app.json.
func Read(root fs.FS) ([]App, []Broken, error) {
	entries, err := fs.ReadDir(root, ".")
	if err != nil {
		return nil, nil, err
	}
	var apps []App
	var broken []Broken
	for _, e := range entries {
		id := e.Name()
		if !e.IsDir() || !folderName.MatchString(id) {
			continue
		}
		if _, err := fs.Lstat(root, path.Join(id, metaFile)); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if len(apps)+len(broken) == MaxApps {
			broken = append(broken, Broken{id, fmt.Sprintf("only the first %d apps are read", MaxApps)})
			break
		}
		app, err := load(root, id)
		if err != nil {
			broken = append(broken, Broken{id, err.Error()})
			continue
		}
		apps = append(apps, app)
	}
	slices.SortFunc(apps, func(a, b App) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return apps, broken, nil
}

// readFile reads a regular file of at most limit bytes; a link is refused.
func readFile(root fs.FS, name string, limit int) ([]byte, error) {
	info, err := fs.Lstat(root, name)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is missing or not a regular file", path.Base(name))
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read", path.Base(name))
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("%s cannot be read", path.Base(name))
	}
	if len(b) > limit || !utf8.Valid(b) {
		return nil, fmt.Errorf("%s is larger than %d KiB or not text", path.Base(name), limit>>10)
	}
	return b, nil
}

func load(root fs.FS, id string) (App, error) {
	meta, err := readFile(root, path.Join(id, metaFile), maxMeta)
	if err != nil {
		return App{}, err
	}
	// The version is read first: a later one may have other keys.
	var version struct {
		Format int `json:"format"`
	}
	if json.Unmarshal(meta, &version) != nil {
		return App{}, errors.New("app.json is not valid JSON")
	}
	if version.Format != Format {
		return App{}, fmt.Errorf("app.json has format %d; this Brine reads format %d", version.Format, Format)
	}
	var app App
	d := json.NewDecoder(bytes.NewReader(meta))
	d.DisallowUnknownFields()
	if err := d.Decode(&app); err != nil {
		return App{}, errors.New("app.json has an unknown key or a value of the wrong type")
	}
	recipe, err := readFile(root, path.Join(id, RecipeFile), maxRecipe)
	if err != nil {
		return App{}, err
	}
	app.ID, app.Recipe = id, string(recipe)
	return app, app.check()
}

// shown reports whether s is one line of text of at most limit characters.
func shown(s string, limit int) bool {
	return utf8.RuneCountInString(s) <= limit && !strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsPrint(r)
	})
}

var (
	inputName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	iconName  = inputName
)

func (a App) check() error {
	if a.Name == "" || !shown(a.Name, maxName) || !shown(a.About, maxAbout) {
		return fmt.Errorf("name (up to %d characters) and about (up to %d) must be one line", maxName, maxAbout)
	}
	if a.Icon != "" && !iconName.MatchString(a.Icon) {
		return errors.New("icon must be the name of one of Brine's icons, such as film")
	}
	if a.Website != "" && (!shown(a.Website, maxAbout) || !webAddress(a.Website)) {
		return errors.New("website must be an http or https address")
	}
	if len(a.Inputs) > maxInputs {
		return fmt.Errorf("more than %d inputs", maxInputs)
	}
	names, variables, secrets := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, in := range a.Inputs {
		if !inputName.MatchString(in.Name) || names[in.Name] {
			return errors.New("an input has a bad or repeated name")
		}
		names[in.Name] = true
		bad := func(why string) error { return fmt.Errorf("input %s: %s", in.Name, why) }
		if in.Label == "" || !shown(in.Label, maxAbout) {
			return bad("needs a label of one line")
		}
		if (in.Type == TypeSecret) != (in.Secret != "") || (in.Secret == "") == (in.Variable == "") {
			return bad("needs a variable, or a secret if its type is secret")
		}
		switch {
		case in.Secret != "":
			if !secretfiles.ValidName(in.Secret) || secrets[in.Secret] || in.Default != "" {
				return bad("bad or repeated secret, or a default")
			}
			secrets[in.Secret] = true
			if !in.Generate && !in.Required {
				return bad("a secret is required unless Brine may make it up")
			}
		default:
			if !configvars.ValidName(in.Variable) || in.Variable == EngineVariable || variables[in.Variable] || in.Generate {
				return bad("bad, reserved or repeated variable")
			}
			variables[in.Variable] = true
		}
		switch in.Type {
		case TypeChoice:
			if len(in.Choices) == 0 || len(in.Choices) > 20 || slices.ContainsFunc(in.Choices, func(c string) bool { return c == "" || !shown(c, maxName) }) {
				return bad("needs up to 20 choices of one line")
			}
		case TypeText, TypeNumber, TypePort, TypeFolder, TypeAddress, TypeYesNo, TypeSecret:
			if len(in.Choices) > 0 {
				return bad("only a choice has choices")
			}
		default:
			return bad("unknown type")
		}
		if in.Default != "" && in.valid(in.Default) != "" {
			return bad("its default is not a value of its type")
		}
	}
	return a.checkRecipe(variables)
}

var (
	// Any read of the recipe, and the one kind an app may make.
	anyRead = regexp.MustCompile(`\bread[?*]?\s*\(`)
	envRead = regexp.MustCompile(`\bread\??\s*\(\s*"env:BRINE_VAR_([A-Z0-9_]{0,128})"\s*\)`)
)

// checkRecipe refuses a recipe that reads anything no input names, or whose
// stack name could not be given.
func (a App) checkRecipe(variables map[string]bool) error {
	reads := envRead.FindAllStringSubmatch(a.Recipe, -1)
	if len(reads) != len(anyRead.FindAllString(a.Recipe, -1)) {
		return errors.New(`compose.pkl may read only variables, written as read("env:BRINE_VAR_NAME")`)
	}
	for _, m := range reads {
		if m[1] != EngineVariable && !variables[m[1]] {
			return fmt.Errorf("compose.pkl reads %s, which no input names", m[1])
		}
	}
	const probe = "catalog-probe"
	if !strings.Contains(pkl.WithStackName(a.Recipe, probe), `"`+probe+`"`) {
		return errors.New(`compose.pkl needs config { name = "my-app" }, which becomes the stack's name`)
	}
	return nil
}

func webAddress(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && u.User == nil
}

var number = regexp.MustCompile(`^-?[0-9]{1,15}(\.[0-9]{1,15})?$`)

// valid returns what is wrong with a non-empty value of a variable, or "".
func (in Input) valid(value string) string {
	if !shown(value, maxValue) {
		return "must be one line of up to 1024 characters"
	}
	switch in.Type {
	case TypeNumber:
		if n, err := strconv.ParseFloat(value, 64); !number.MatchString(value) || err != nil || math.IsInf(n, 0) {
			return "must be a number"
		}
	case TypePort:
		if n, err := strconv.ParseUint(value, 10, 16); err != nil || n == 0 {
			return "must be a port from 1 to 65535"
		}
	case TypeFolder:
		if !path.IsAbs(value) || path.Clean(value) != value || value == "/" {
			return "must be the full path of a folder, such as /srv/media"
		}
	case TypeAddress:
		// A password in an address would be a variable, which is shown.
		if !webAddress(value) {
			return "must be an http or https address without a user or password"
		}
	case TypeChoice:
		if !slices.Contains(in.Choices, value) {
			return "is not one of the choices"
		}
	case TypeYesNo:
		if value != "true" && value != "false" {
			return "must be yes or no"
		}
	}
	return ""
}

// Answers is what a filled form gives a stack.
type Answers struct {
	Variables map[string]string
	Secrets   []Secret
}

// Secret is one secret to write. Value is nil when none was typed or made up.
type Secret struct {
	Name  string
	Value []byte
}

// SecretNames are the secrets the app's stack needs.
func (a App) SecretNames() []string {
	var names []string
	for _, in := range a.Inputs {
		if in.Secret != "" {
			names = append(names, in.Secret)
		}
	}
	return names
}

// Problem is what is wrong with the value of one input.
type Problem struct{ Input, Label, Why string }

func (p Problem) String() string { return p.Label + ": " + p.Why }

// Answer checks a submitted form and returns the variables of a stack for an
// engine of "docker" or "podman", and its secrets. Every refused value is
// reported, and no problem repeats a value. With secrets false none is read or
// made up.
func (a App) Answer(engine string, value func(input string) string, secrets bool) (Answers, []Problem) {
	out := Answers{Variables: map[string]string{EngineVariable: engine}}
	var problems []Problem
	refuse := func(in Input, why string) { problems = append(problems, Problem{in.Name, in.Label, why}) }
	for _, in := range a.Inputs {
		if in.Secret != "" {
			secret := Secret{Name: in.Secret}
			if secrets {
				// Spaces are part of a password.
				switch v := value(in.Name); {
				case v != "":
					if len(v) > secretfiles.MaxValue {
						refuse(in, "is too long")
					}
					secret.Value = []byte(v)
				case in.Generate:
					secret.Value = generate()
				default:
					refuse(in, "is required")
				}
			}
			out.Secrets = append(out.Secrets, secret)
			continue
		}
		v := strings.TrimSpace(value(in.Name))
		if v == "" {
			if in.Required {
				refuse(in, "is required")
			}
			continue
		}
		if why := in.valid(v); why != "" {
			refuse(in, why)
			continue
		}
		out.Variables[in.Variable] = v
	}
	if len(problems) > 0 {
		return Answers{}, problems
	}
	return out, nil
}

// generate makes up a secret: 32 random bytes as one line.
func generate() []byte {
	b := make([]byte, 32)
	rand.Read(b) // never fails
	return []byte(base64.RawURLEncoding.EncodeToString(b))
}
