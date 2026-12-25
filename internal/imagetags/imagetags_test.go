package imagetags

import (
	"errors"
	"strings"
	"testing"
)

// Tags as the registries have them, written by hand, traps included.
var repositories = map[string]string{
	"postgres": `latest alpine bookworm 9.6.24 15 15.7 16 16.2 16.3 17 17.0 17.2 17rc1 17beta2 18beta1
		16-alpine 17-alpine 16.2-alpine 16.3-alpine 17.2-alpine 16.2-alpine3.19 16.3-alpine3.19 16.3-alpine3.20 17.2-alpine3.20
		16-bookworm 17-bookworm 16.2-bookworm 16.3-bookworm 18beta1-bookworm`,
	"nginx": `latest mainline stable alpine perl 1 1.25 1.25.3 1.25.5 1.26 1.26.2 1.27 1.27.3
		1.25.3-alpine 1.25.5-alpine 1.27.3-alpine 1.27.3-alpine-slim 1.27.3-alpine-perl 1.27.3-perl 1.27.3-bookworm`,
	"sonarr": `latest develop nightly 4.0.9 4.0.10 5.14 version-4.0.9.2244 version-4.0.10.2544 amd64-latest
		4.0.9.2244-ls258 4.0.9.2244-ls260 4.0.10.2544-ls261 4.0.11.2697-develop-ls1 5.0.0.100-nightly-ls2
		amd64-4.0.10.2544-ls261 2.0.0.5344-ls258`,
	"transmission": `4.0.5-r0-ls228 4.0.6-r0-ls234 4.0.6-r2-ls240 4.0.6-ubu2404-ls250`,
	"grafana": `latest main 10.4.2 10.4.10 10.4.2-ubuntu 10.4.10-ubuntu 11.0.0 11.1.0 11.1.4 11.2.0-security-01
		11.3.0-beta1 11.3.0-preview 11.0.0-68879 12.0.0-pre 9.5.21 main-ubuntu`,
	"traefik": `latest v2.11 v2.11.2 v2.11.14 v3.0 v3.0.4 v3.2 v3.2.1 3.0 3.2 v3.3.0-rc1 v3.3.0-rc2 v4.0.0-ea1
		mimolette v3.2.1-windowsservercore-ltsc2022 v3.0.4-nanoserver-ltsc2022 experimental-v3.0`,
	"gitea": `latest dev nightly 1 1.21 1.21.11 1.22 1.22.1 1.22.6 1.23.0-rc0 1.22-nightly 1.23-dev
		1-rootless 1.22.1-rootless 1.22.6-rootless 1.23.0-rc0-rootless`,
	"home-assistant": `latest stable beta dev rc 2023.12.4 2024.1.0 2024.1.5 2024.1.6 2024.6 2024.6.4 2024.10.10
		2024.11.3 2024.12.0b1 2024.12.0.dev202411210217 2025.1.0b0 2025.1.2`,
	"dated": `20240101 20240301 2024-01-01 2024-03-01 2024.01.15 2024.03.20 7 8 2024 2025 1234567 9f8e7d6 1.2.3-9f8e7d6 1.2.4-1a2b3c4
		sha-9f8e7d6 2.4.1-1 2.4.1-2 2.4.2-1`,
}

func TestSince(t *testing.T) {
	for _, c := range []struct{ repository, deployed, want string }{
		{"postgres", "16-alpine", "major:17-alpine"},
		{"postgres", "16", "major:17"},
		{"postgres", "16.2", "minor:16.3 major:17.2"},
		{"postgres", "16.2-alpine", "minor:16.3-alpine major:17.2-alpine"},
		{"postgres", "16.2-alpine3.19", "minor:16.3-alpine3.19"},
		{"postgres", "16.2-bookworm", "minor:16.3-bookworm"},
		{"postgres", "17.2", ""},
		{"nginx", "1.25.3", "patch:1.25.5 minor:1.27.3"},
		{"nginx", "1.25.3-alpine", "patch:1.25.5-alpine minor:1.27.3-alpine"},
		{"nginx", "1.25", "minor:1.27"},
		{"nginx", "1", ""},
		{"sonarr", "4.0.9.2244-ls258", "patch:4.0.10.2544-ls261"},
		{"sonarr", "4.0.10.2544-ls261", ""},
		{"sonarr", "version-4.0.9.2244", "patch:version-4.0.10.2544"},
		{"sonarr", "4.0.9", "patch:4.0.10"},
		{"transmission", "4.0.5-r0-ls228", "patch:4.0.6-r2-ls240"},
		{"transmission", "4.0.6-r0-ls234", "patch:4.0.6-r2-ls240"},
		{"grafana", "10.4.2", "patch:10.4.10 major:11.1.4"},
		{"grafana", "10.4.2-ubuntu", "patch:10.4.10-ubuntu"},
		{"grafana", "11.0.0", "minor:11.1.4"},
		{"traefik", "v2.11.2", "patch:v2.11.14 major:v3.2.1"},
		{"traefik", "v3.0", "minor:v3.2"},
		{"traefik", "3.0", "minor:3.2"},
		{"traefik", "v3.3.0-rc1", "patch:v3.3.0-rc2"},
		{"gitea", "1.21.11", "minor:1.22.6"},
		{"gitea", "1.22.1-rootless", "patch:1.22.6-rootless"},
		{"gitea", "1.22", ""},
		{"home-assistant", "2024.1.5", "patch:2024.1.6 minor:2024.11.3 major:2025.1.2"},
		{"home-assistant", "2024.10.10", "minor:2024.11.3 major:2025.1.2"},
		{"home-assistant", "2025.1.2", ""},
		{"dated", "7", "major:8"},
		{"dated", "2.4.1-1", "patch:2.4.2-1"},
	} {
		got, err := Since(c.deployed, strings.Fields(repositories[c.repository]))
		var said []string
		for _, n := range got {
			said = append(said, n.Step+":"+n.Tag)
		}
		if err != nil || strings.Join(said, " ") != c.want {
			t.Errorf("%s:%s = %q %v, want %q", c.repository, c.deployed, said, err, c.want)
		}
	}
}

func TestSinceCannotTell(t *testing.T) {
	for want, tags := range map[error]string{
		ErrNotVersion: "latest stable alpine bookworm lts-alpine nightly",
		ErrDate:       "20240101 2024-03-01 2024.01.15 2024.03.20 1234567",
		ErrCommit:     "9f8e7d6 sha-9f8e7d6 1.2.3-9f8e7d6",
		ErrUnclear:    "17rc1 alpine3.19 2024.12.0b1 amd64-4.0.9 RELEASE.2024-01-01T00-00-00Z",
	} {
		for tag := range strings.FieldsSeq(tags) {
			if got, err := Since(tag, strings.Fields(repositories["dated"])); !errors.Is(err, want) || got != nil {
				t.Errorf("%s: %v %v, want %v", tag, got, err, want)
			}
		}
	}
}

// Steps says what Since can find.
func TestSteps(t *testing.T) {
	for tag, want := range map[string]string{
		"17.2.1": "patch minor major", "v1.2.3-alpine": "patch minor major", "17.2": "minor major", "17.2-alpine": "minor major", "17": "major",
		"17-r2": "patch major", "latest": "", "2024-01-31": "", "0.9.1": "patch minor major",
	} {
		if got := strings.Join(Steps(tag), " "); got != want {
			t.Errorf("%s: %q, want %q", tag, got, want)
		}
	}
	for tag, want := range map[string]bool{"0.9.1": true, "v0.9": true, "1.0": false, "0": false, "latest": false} {
		if Early(tag) != want {
			t.Errorf("%s: early is not %v", tag, want)
		}
	}
}
