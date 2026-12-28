package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/store"
	"github.com/umayr/brine/internal/testutil"
)

func TestAPIListsAndDeletesAnUnreadableStack(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	st := testutil.Stacks(t, root)
	folder := filepath.Join(root, "stacks", "half")
	testutil.OK(t, os.Mkdir(folder, 0o700))
	r := chi.NewRouter()
	mount(t, r, Deps{Stacks: st})
	do := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	if code, body := do(http.MethodGet, "/api/stacks", ""); code != 200 || !strings.Contains(body, `{"name":"half","unreadable":true}`) {
		t.Fatalf("list: %d %s", code, body)
	}
	for _, refused := range []string{"", `{"confirm":"other"}`, `{"confirm":"half","remove_containers":true}`, `{"confirm":"half","forget":true}`} {
		if code, body := do(http.MethodDelete, "/api/stacks/local/half", refused); code < 400 {
			t.Fatalf("%q: %d %s", refused, code, body)
		}
		if _, err := os.Stat(folder); err != nil {
			t.Fatalf("%q deleted the folder", refused)
		}
	}
	if code, body := do(http.MethodDelete, "/api/stacks/local/half", `{"confirm":"half"}`); code != 204 {
		t.Fatalf("delete: %d %s", code, body)
	}
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Fatal("still there", err)
	}
}

// One folder in a stack's files that Brine may not empty, as a container running as
// root leaves it, is enough: Delete fails after it has removed meta.json.
func TestAHalfDeletedStackIsNotInTheWayForever(t *testing.T) {
	for name, id := range map[string]store.StackID{"the name as ID": "web", "an ID of its own": "_0123456789abcdef0123456789abcdef"} {
		t.Run(name, func(t *testing.T) { halfDeleted(t, id) })
	}
}

func halfDeleted(t *testing.T, id store.StackID) {
	if os.Getuid() == 0 {
		t.Skip("root may delete anything")
	}
	root := t.TempDir()
	st, err := testutil.NewFSStore(root)
	testutil.OK(t, err)
	testutil.Create(t, st, "db", "name = \"db\"\n")
	st.SetNewID(func(string) store.StackID { return id })
	made := testutil.Create(t, st, "web", "name = \"web\"\n")
	st.SetNewID(func(name string) store.StackID { return store.StackID(name) })
	data := filepath.Join(root, "stacks", string(id), "data")
	testutil.Write(t, filepath.Join(data, "file"), "x")
	testutil.OK(t, os.Chmod(data, 0o500))
	t.Cleanup(func() { _ = os.Chmod(data, 0o700) })
	if err := st.Delete(made.ID); err == nil {
		t.Fatal("it was deleted")
	}

	r := chi.NewRouter()
	mount(t, r, Deps{Stacks: st})
	do := func(method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.String()
	}
	_, list := do(http.MethodGet, "/api/stacks", "")
	t.Log("the list:", list)

	if code, body := do(http.MethodPost, "/api/stacks", `{"name":"other","pkl_content":"name = \"other\"\n"}`); code != http.StatusCreated {
		t.Errorf("a stack of another name cannot be made: %d %s", code, body)
	}
	broken, err := st.Unreadable()
	if err != nil || len(broken) != 1 {
		t.Fatal(broken, err)
	}
	// What was in the way is put right, and Delete is pressed again, with the name the
	// list shows.
	testutil.OK(t, os.Chmod(data, 0o700))
	name := broken[0].Name
	if code, body := do(http.MethodDelete, "/api/stacks/local/"+name, `{"remove_containers":false,"confirm":"`+name+`"}`); code != http.StatusNoContent {
		t.Errorf("it cannot be deleted either: %d %s", code, body)
	}
}

// Two hosts can each have a damaged stack of one name, or one a damaged and one a
// healthy one: a delete takes the one the address names, and the other stays.
func TestAPIDeletesTheUnreadableStackOfTheAddressedHost(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		own, other string // each folder's metadata
		at         string // the address of the one deleted
		gone, kept string
	}{
		"both damaged, the other host's": {`{"name":"web","entrypoint":"../x"}`, `{"name":"web","host":"h1","entrypoint":"../x"}`, "h1", "web-of-h1", "web"},
		"both damaged, this machine's":   {`{"name":"web","entrypoint":"../x"}`, `{"name":"web","host":"h1","entrypoint":"../x"}`, "local", "web", "web-of-h1"},
		"the old one says nothing":       {"{", "", "local", "web", "web-of-h1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			st := testutil.Stacks(t, root)
			testutil.Create(t, st, "web", "// old\n")
			st.SetNewID(func(string) store.StackID { return "web-of-h1" })
			_, err := st.CreateFiles("h1", "web", "compose.pkl", map[string]string{"compose.pkl": "// h1\n"})
			testutil.OK(t, err)
			for id, meta := range map[string]string{"web": c.own, "web-of-h1": c.other} {
				if meta != "" {
					testutil.Write(t, filepath.Join(root, "stacks", id, "meta.json"), meta)
				}
			}
			r := chi.NewRouter()
			mount(t, r, Deps{Stacks: st})
			do := func(method, path, body string) (int, string) {
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
				return w.Code, w.Body.String()
			}
			// A healthy namesake stays usable all the time.
			healthy := func(when string) {
				if c.other != "" {
					return
				}
				if code, body := do(http.MethodGet, "/api/stacks/h1/web", ""); code != 200 {
					t.Errorf("%s, the healthy one: %d %s", when, code, body)
				}
			}
			healthy("before")
			// The list says which host, where that is known.
			code, list := do(http.MethodGet, "/api/stacks", "")
			want := `{"host":"h1","name":"web","unreadable":true}`
			if c.other == "" {
				want = `{"name":"web","unreadable":true}`
			}
			if code != 200 || !strings.Contains(list, want) {
				t.Errorf("list: %d %s", code, list)
			}
			if code, body := do(http.MethodDelete, "/api/stacks/"+c.at+"/web", `{"confirm":"web"}`); code != http.StatusNoContent {
				t.Fatalf("delete: %d %s", code, body)
			}
			if _, err := os.Stat(filepath.Join(root, "stacks", c.gone)); !os.IsNotExist(err) {
				t.Error("the addressed one is still there", err)
			}
			if _, err := os.Stat(filepath.Join(root, "stacks", c.kept, "meta.json")); err != nil {
				t.Error("the other was deleted", err)
			}
			healthy("after")
		})
	}
}
