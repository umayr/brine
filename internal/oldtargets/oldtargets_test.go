package oldtargets

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The fixture is a registry an earlier release wrote: two HTTPS targets and an
// SSH entry from a still older one. Its pairings are synthetic.
func TestListReadsOnlyTheIDs(t *testing.T) {
	got, err := List("testdata")
	if err != nil {
		t.Fatal(err)
	}
	want := []Target{{ID: "https-a", HTTPS: true}, {ID: "ssh-box"}, {ID: "https-b", HTTPS: true}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v", got)
	}
	raw, _ := os.ReadFile("testdata/targets.json")
	for _, secret := range []string{"AgICAgICAgICAgICAgICAgICAgICAgICAgICAgICAgI", "192.168.0.5", "certificateSha256"} {
		if !strings.Contains(string(raw), secret) {
			t.Fatalf("the fixture lacks %q", secret)
		}
		if strings.Contains(fmt.Sprintf("%#v", got), secret) {
			t.Fatalf("the list holds %q", secret)
		}
	}
}

// Nothing decoded can hold the bearer or the address: Target has only an ID and
// a flag, so a pairing has nowhere to go.
func TestTargetCannotHoldACredential(t *testing.T) {
	typ := reflect.TypeOf(Target{})
	var fields []string
	for i := range typ.NumField() {
		fields = append(fields, typ.Field(i).Name+" "+typ.Field(i).Type.String())
	}
	if !slices.Equal(fields, []string{"ID string", "HTTPS bool"}) {
		t.Fatalf("Target has %v", fields)
	}
}

func TestListWithoutAFileIsNoList(t *testing.T) {
	if got, err := List(t.TempDir()); got != nil || err != nil {
		t.Fatalf("%v %v", got, err)
	}
}

func TestListThatCannotBeReadSaysSo(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON":     "{",
		"no targets":   `{"version":2}`,
		"no ID":        `{"targets":[{"https_address":"a"}]}`,
		"duplicate ID": `{"targets":[{"id":"a"},{"id":"a"}]}`,
		"odd ID":       `{"targets":[{"id":"../a"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "targets.json"), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := List(dir); err != ErrUnreadable {
				t.Fatalf("%v", err)
			}
		})
	}
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(dir, "targets.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := List(dir); err != ErrUnreadable {
		t.Fatalf("a link: %v", err)
	}
	// A FIFO would block a plain open until a writer came: startup must not hang.
	for name, create := range map[string]func(string) error{
		"a FIFO":      func(p string) error { return syscall.Mkfifo(p, 0o600) },
		"a directory": func(p string) error { return os.Mkdir(p, 0o700) },
	} {
		dir := t.TempDir()
		if err := create(filepath.Join(dir, "targets.json")); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := List(dir); done <- err }()
		select {
		case err := <-done:
			if err != ErrUnreadable {
				t.Fatalf("%s: %v", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: List blocked", name)
		}
	}
}
