package dill

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/umayr/brine/internal/configvars"
	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

const heldRecipe = `amends "dill.pkl"
name = "p"
engine = "docker"
secrets { "db" }
services {
  ["web"] {
    image = %s
    restart = "no"
    secrets { ["db"] { uid = 7 } }
  }
}
`

// While a stack is held nothing evaluates its source but for the secret files it
// needs, and that without a variable's value, or the network like any.
func TestHeldSourceIsOnlyEvaluatedConfined(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var connections atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			connections.Add(1)
			c.Close()
		}
	}()
	recipe := func(image string) string {
		return inProcessProject(t, inProcessSchema(t), fmt.Sprintf(heldRecipe, image))
	}
	const value = "value-of-the-variable"
	r := inProcessRunner(t, inProcessPkl(t))
	data := t.TempDir()
	st, err := testutil.NewFSStore(data)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Create(inProcessStack, ""); err != nil {
		t.Fatal(err)
	}
	if r.Variables, err = configvars.New(data, st); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(r.Variables.Set(inProcessStack, "KEY", value, false), r.Variables.Set(inProcessStack, "N", "42", false)); err != nil {
		t.Fatal(err)
	}
	held := errors.New("held")
	r.Held = func(stack store.StackID) error {
		if stack != inProcessStack {
			t.Errorf("asked of %q", stack)
		}
		return held
	}
	plain := recipe(`"busybox:\(read("env:DILL_VAR_N").toInt())"`)
	text := "x = 1\n"
	_, jobs := r.Jobs(t.Context(), plain)
	_, copied := r.Copy(t.Context(), plain)
	for name, err := range map[string]error{"jobs": jobs, "copy": copied, "validate": r.Validate(t.Context(), plain), "validate a text": r.ValidateContent(t.Context(), plain, text)} {
		if !errors.Is(err, held) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, err := r.ConfinedSecrets(t.Context(), plain); err != nil || len(got) != 1 || got[0].Name != "db" || got[0].UID != 7 {
		t.Errorf("got %+v, %v", got, err)
	}
	for name, image := range map[string]string{
		"network": `read("https://` + ln.Addr().String() + `/" + read("env:DILL_VAR_KEY")).text`,
		"value":   `throw("it is " + read("env:DILL_VAR_KEY"))`,
	} {
		if _, err := r.ConfinedSecrets(t.Context(), recipe(image)); err == nil || strings.Contains(err.Error(), value) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := connections.Load(); n != 0 {
		t.Errorf("%d connections were made", n)
	}
}
