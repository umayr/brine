package auth

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEveryRouteOfAHeldPersonHasARole(t *testing.T) {
	for route := range heldRoutes {
		if _, ok := routeRoles[route]; !ok && !personRoutes[route] {
			t.Errorf("%s is open to a held person and is in neither routeRoles nor personRoutes", route)
		}
	}
}

func TestPeopleFileLines(t *testing.T) {
	// Someone without lines is written as they were before there were any.
	plain := `{"handle":"person:a","issuer":"https://id.test","sub":"a","role":"viewer","had":true,"seen":"2026-01-02T03:04:05Z"}`
	var one storedPerson
	if err := json.Unmarshal([]byte(plain), &one); err != nil {
		t.Fatal(err)
	}
	if again, err := json.Marshal(one); err != nil || string(again) != plain {
		t.Fatalf("written as %s, %v", again, err)
	}

	file := func(role, lines string) string {
		return `{"people":[{"handle":"` + personPrefix + `a","issuer":"https://id.test","sub":"a",` + role + `"lines":[` + lines + `],"seen":"2026-01-02T03:04:05Z"}],"tokens":[]}`
	}
	stack := `{"stack":{"id":"web","name":"web","made":"2026-01-02T03:04:05Z"},"level":"deploy"}`
	for _, good := range []string{`{"all_stacks":true,"level":"view"}`, `{"group":"g1","level":"deploy"}`, `{"all_stacks":true,"level":"propose"}`, stack} {
		if _, err := parsePeople([]byte(file("", good))); err != nil {
			t.Errorf("%s is refused: %v", good, err)
		}
	}
	many := strings.TrimSuffix(strings.Repeat(`{"all_stacks":true,"level":"view"},`, maxLines+1), ",")
	for name, bad := range map[string]string{
		"a level kept for later": `{"all_stacks":true,"level":"edit"}`,
		"another":                `{"all_stacks":true,"level":"own"}`,
		"no level":               `{"all_stacks":true}`,
		"no target":              `{"level":"view"}`,
		"two targets":            `{"all_stacks":true,"group":"g1","level":"view"}`,
		"an unknown field":       `{"all_stacks":true,"level":"view","host":"nas"}`,
		"too many":               many,
	} {
		if _, err := parsePeople([]byte(file("", bad))); err == nil {
			t.Errorf("%s is read", name)
		}
	}
	if _, err := parsePeople([]byte(file(`"role":"viewer",`, stack))); err == nil {
		t.Error("a role and lines at once are read")
	}
}

// What cannot be read gives nothing, and is not said to be lost.
func TestMayProposeSaysWhenItCannotTell(t *testing.T) {
	rig := newPeopleRig(t)
	made := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ask := func(when string) {
		t.Helper()
		if may, err := rig.a.MayPropose(personPrefix+"a", "web", made); may || !errors.Is(err, ErrAccessUnread) {
			t.Error(when, may, err)
		}
	}
	ask("with sign-in off")
	rig.a.oidc = &provider{}
	rig.a.people.broken = true
	ask("with the people unreadable")
}

// A level above propose saves the files itself, and is not offered Propose.
func TestOnlyTheLevelProposeIsOfferedIt(t *testing.T) {
	for level, want := range map[Level]bool{LevelDeploy: false, LevelPropose: true, LevelPropose + 1: false} {
		info := requestInfo{method: "cookie", person: personPrefix + "a", held: &access{all: level}}
		if _, ok := ProposingPerson(context.WithValue(context.Background(), ctxKey{}, info), "web", time.Time{}); ok != want {
			t.Errorf("level %d: %v", level, ok)
		}
	}
}
