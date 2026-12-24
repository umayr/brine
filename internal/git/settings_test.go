package git

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	f := OpenSettings(dir)
	if s, err := f.Read(); err != nil || s.Submodules || s.PollInterval != "" || s.SubmoduleHosts != nil {
		t.Fatal(s, err)
	}
	if err := f.Save(Settings{PollInterval: " 9m ", Submodules: true, SubmoduleHosts: []string{"Forge.example.invalid:443", "forge.example.invalid:22", "other.example.invalid:8443"}}); err != nil {
		t.Fatal(err)
	}
	want := []string{"forge.example.invalid", "other.example.invalid:8443"}
	s, err := OpenSettings(dir).Read()
	if err != nil || !s.Submodules || s.PollInterval != "9m" || !slices.Equal(s.SubmoduleHosts, want) {
		t.Fatal(s, err)
	}
	for _, bad := range []Settings{
		{PollInterval: "1s"}, {PollInterval: "often"}, {SubmoduleHosts: []string{"https://forge.example.invalid/a"}},
		{SubmoduleHosts: []string{"user@forge.example.invalid"}}, {SubmoduleHosts: []string{"-oProxyCommand=x"}}, {SubmoduleHosts: []string{"*"}},
	} {
		if err := f.Save(bad); err == nil {
			t.Error("saved", bad)
		}
	}
	if again, err := f.Read(); err != nil || !slices.Equal(again.SubmoduleHosts, want) {
		t.Fatal(again, err)
	}
	// An unreadable file is no default.
	if err := os.WriteFile(filepath.Join(dir, SettingsName), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Read(); err == nil {
		t.Fatal("read")
	}
	if _, _, err := f.New("", nil); err == nil {
		t.Fatal("a new repository got a default that is not known")
	}
}
