package importer

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/umayr/brine/dill/internal/config"
)

func TestProcessFieldsRender(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"read_only true", "read_only: true", "readOnlyRootFilesystem = true"},
		{"read_only false", "read_only: false", "readOnlyRootFilesystem = false"},
		{"group_add mixed", "group_add: ['65532', video, 44, \"007\"]", `groupAdd { 65532; "video"; 44; 7 }`},
		{"platform", "platform: linux/arm/v7", `platform = "linux/arm/v7"`},
		{"working_dir", "working_dir: /app", `workingDir = "/app"`},
		{"working_dir root", "working_dir: /", `workingDir = "/"`},
		{"hosts colon", "extra_hosts: ['DB.example:10.0.0.1']", `new ExtraHost { hostname = "db.example"; address = "10.0.0.1" }`},
		{"hosts equals", "extra_hosts: ['db=10.0.0.1']", `new ExtraHost { hostname = "db"; address = "10.0.0.1" }`},
		{"hosts bare v6", "extra_hosts: ['db:::1']", `address = "::1"`},
		{"hosts bracket v6", "extra_hosts: ['db=[2001:DB8::1]']", `address = "2001:db8::1"`},
		{"hosts gateway", "extra_hosts: ['gw:host-gateway']", `address = "host-gateway"`},
		{"hosts mapping", "extra_hosts:\n      db: 10.0.0.1\n      gw: host-gateway", `new ExtraHost { hostname = "gw"; address = "host-gateway" }`},
		{"hosts same name twice", "extra_hosts: ['a:10.0.0.1', 'a:::1']", `new ExtraHost { hostname = "a"; address = "::1" }`},
		{"logging json-file", "logging: {driver: json-file}", "logging = new JsonFileLogging {}"},
		{"logging sizes", "logging:\n      driver: json-file\n      options:\n        max-size: 10m\n        max-file: \"3\"\n        compress: \"true\"", "logging = new JsonFileLogging { maxSize = 10.mb; maxFile = 3; compress = true }"},
		{"logging ints", "logging:\n      driver: local\n      options: {max-size: 5k, max-file: 7, compress: false}", "logging = new LocalLogging { maxSize = 5.kb; maxFile = 7; compress = false }"},
		{"logging 1g", "logging: {driver: json-file, options: {max-size: 1g}}", "maxSize = 1.gb"},
		{"logging bytes", "logging: {driver: json-file, options: {max-size: 1500b}}", "maxSize = 1500.b"},
		{"logging fraction", "logging: {driver: json-file, options: {max-size: 1.5m}}", "maxSize = 1500.kb"},
		{"logging journald", "logging: {driver: journald}", "logging = new JournaldLogging {}"},
		{"logging none", "logging: {driver: none}", "logging = new NoLogging {}"},
		{"tmpfs string", "tmpfs: /run", `new TmpfsMount { target = "/run" }`},
		{"tmpfs list", "tmpfs: [/run, /tmp]", `new TmpfsMount { target = "/tmp" }`},
		{"tmpfs options", "tmpfs:\n      - /run:rw,size=64m,mode=1777,exec,suid,dev", `new TmpfsMount { target = "/run"; size = 64.mib; mode = 0o1777; noexec = false; nosuid = false; nodev = false }`},
		{"tmpfs explicit defaults", "tmpfs: ['/run:noexec,nosuid,nodev,size=1048576']", `new TmpfsMount { target = "/run"; size = 1.mib }`},
		{"tmpfs bytes size", "tmpfs: ['/run:size=100']", "size = 100.b"},
		{"tmpfs mode 0", "tmpfs: ['/run:mode=0']", "mode = 0o0"},
		{"tmpfs with bind", "volumes: ['/h:/data']\n    tmpfs: /run", `new TmpfsMount { target = "/run" }`},
	} {
		out, err := convertService(t, "    "+tc.body+"\n")
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: missing %q in\n%s", tc.name, tc.want, out)
		}
	}
}

func TestProcessFieldsReject(t *testing.T) {
	for name, body := range map[string]string{
		"read_only string":       `read_only: "true"`,
		"read_only int":          `read_only: 1`,
		"group_add empty":        `group_add: []`,
		"group_add scalar":       `group_add: video`,
		"group_add duplicate":    `group_add: ['5', 5]`,
		"group_add name dup":     `group_add: [video, video]`,
		"group_add bad name":     `group_add: ['1abc']`,
		"group_add space":        `group_add: ['a b']`,
		"group_add too long":     `group_add: ['` + strings.Repeat("g", 33) + `']`,
		"group_add negative":     `group_add: [-1]`,
		"group_add large":        `group_add: [4294967296]`,
		"group_add large str":    `group_add: ['4294967296']`,
		"group_add interp":       `group_add: ['${G}']`,
		"group_add map":          `group_add: [{a: b}]`,
		"platform unknown":       `platform: linux/mips`,
		"platform bare":          `platform: amd64`,
		"platform interp":        `platform: "${P}"`,
		"working_dir relative":   `working_dir: app`,
		"working_dir dotdot":     `working_dir: /a/../b`,
		"working_dir trailing":   `working_dir: /app/`,
		"working_dir interp":     `working_dir: "${W}"`,
		"hosts empty":            `extra_hosts: []`,
		"hosts scalar":           `extra_hosts: db:10.0.0.1`,
		"hosts no separator":     `extra_hosts: ['db']`,
		"hosts no address":       `extra_hosts: ['db:']`,
		"hosts bad address":      `extra_hosts: ['db:nope']`,
		"hosts hostname addr":    `extra_hosts: ['db:other.example']`,
		"hosts bad name":         `extra_hosts: ['-db:10.0.0.1']`,
		"hosts empty name":       `extra_hosts: [':10.0.0.1']`,
		"hosts duplicate":        `extra_hosts: ['a:10.0.0.1', 'A=10.0.0.1']`,
		"hosts map list value":   `extra_hosts: {db: ['10.0.0.1']}`,
		"hosts map int":          `extra_hosts: {db: 1}`,
		"hosts interp":           `extra_hosts: ['db:${IP}']`,
		"hosts zone":             `extra_hosts: ['db:fe80::1%eth0']`,
		"logging scalar":         `logging: json-file`,
		"logging no driver":      `logging: {options: {max-size: 1m}}`,
		"logging syslog":         `logging: {driver: syslog}`,
		"logging unknown key":    `logging: {driver: json-file, tag: x}`,
		"logging unknown opt":    `logging: {driver: json-file, options: {labels: x}}`,
		"logging journald opts":  `logging: {driver: journald, options: {tag: x}}`,
		"logging none opts":      `logging: {driver: none, options: {max-size: 1m}}`,
		"logging empty opts":     `logging: {driver: json-file, options: {}}`,
		"logging size bad":       `logging: {driver: json-file, options: {max-size: 10x}}`,
		"logging size zero":      `logging: {driver: json-file, options: {max-size: 0}}`,
		"logging size negative":  `logging: {driver: json-file, options: {max-size: -1m}}`,
		"logging size interp":    `logging: {driver: json-file, options: {max-size: "${S}"}}`,
		"logging size fraction":  `logging: {driver: json-file, options: {max-size: 1.0001k}}`,
		"logging file zero":      `logging: {driver: json-file, options: {max-size: 1m, max-file: 0}}`,
		"logging file big":       `logging: {driver: json-file, options: {max-size: 1m, max-file: 1001}}`,
		"logging file text":      `logging: {driver: json-file, options: {max-size: 1m, max-file: three}}`,
		"logging file negative":  `logging: {driver: json-file, options: {max-size: 1m, max-file: -1}}`,
		"logging compress bad":   `logging: {driver: json-file, options: {max-size: 1m, compress: "1"}}`,
		"logging file no size":   `logging: {driver: json-file, options: {max-file: 3}}`,
		"logging compress alone": `logging: {driver: local, options: {compress: "true"}}`,
		"tmpfs empty list":       `tmpfs: []`,
		"tmpfs map":              `tmpfs: {/run: ""}`,
		"tmpfs relative":         `tmpfs: run`,
		"tmpfs root":             `tmpfs: /`,
		"tmpfs dotdot":           `tmpfs: /a/../b`,
		"tmpfs trailing":         `tmpfs: /run/`,
		"tmpfs ro":               `tmpfs: ['/run:ro']`,
		"tmpfs unknown opt":      `tmpfs: ['/run:uid=1']`,
		"tmpfs flag value":       `tmpfs: ['/run:noexec=1']`,
		"tmpfs size no value":    `tmpfs: ['/run:size']`,
		"tmpfs size zero":        `tmpfs: ['/run:size=0']`,
		"tmpfs size unit":        `tmpfs: ['/run:size=1mb']`,
		"tmpfs size percent":     `tmpfs: ['/run:size=50%']`,
		"tmpfs mode letters":     `tmpfs: ['/run:mode=abc']`,
		"tmpfs mode eight":       `tmpfs: ['/run:mode=8']`,
		"tmpfs mode big":         `tmpfs: ['/run:mode=10000']`,
		"tmpfs mode empty":       `tmpfs: ['/run:mode=']`,
		"tmpfs conflict":         `tmpfs: ['/run:noexec,exec']`,
		"tmpfs repeat":           `tmpfs: ['/run:size=1m,size=2m']`,
		"tmpfs empty option":     `tmpfs: ['/run:noexec,,nosuid']`,
		"tmpfs duplicate":        `tmpfs: [/run, /run]`,
		"tmpfs bind collision":   "volumes: ['/h:/run']\n    tmpfs: /run",
		"tmpfs interp":           `tmpfs: ['${T}']`,
	} {
		_, err := convertService(t, "    "+body+"\n")
		if err == nil || !strings.Contains(err.Error(), "compose line") {
			t.Errorf("%s: expected line-numbered error, got %v", name, err)
		}
	}
}

func TestProcessFieldDiagnosticsDoNotIncludeInput(t *testing.T) {
	for _, body := range []string{
		"group_add: [secret_value!]", "platform: secret_value", "working_dir: secret_value", "extra_hosts: ['secret_value:nope']",
		"extra_hosts: ['host:secret_value']", "extra_hosts: ['secret_value']", "logging: {driver: secret_value}",
		"logging: {driver: json-file, options: {secret_value: 1}}", "logging: {driver: json-file, options: {max-size: secret_value}}",
		"logging: {driver: json-file, options: {max-size: 1m, compress: secret_value}}",
		"tmpfs: ['/run:secret_value']", "tmpfs: ['/run:size=secret_value']", "tmpfs: ['/run:mode=secret_value']", "tmpfs: ['secret_value']",
		"command: \"run 'secret_value\"", "command: \"run secret_value;\"", "command: \"run $secret_value\"", "command: \"run `secret_value`\"",
	} {
		_, err := convertService(t, "    "+body+"\n")
		if err == nil || strings.Contains(err.Error(), "secret_value") {
			t.Errorf("%s: diagnostic leaked input or was accepted: %v", body, err)
		}
	}
}

func TestSplitShellCommand(t *testing.T) {
	for in, want := range map[string][]string{
		`run`:                                  {"run"},
		"  a   b\tc\n d ":                      {"a", "b", "c", "d"},
		`sh -c 'echo "hi there"'`:              {"sh", "-c", `echo "hi there"`},
		`sh -c "echo 'x y'"`:                   {"sh", "-c", "echo 'x y'"},
		`a "b c" 'd e' f"g h"i`:                {"a", "b c", "d e", "fg hi"},
		`a ""`:                                 {"a", ""},
		`a '' b`:                               {"a", "", "b"},
		`a\ b c`:                               {"a b", "c"},
		`a \"b\"`:                              {`a`, `"b"`},
		`"a\"b" "c\\d" "e\$" "g\` + "`" + `h"`: {`a"b`, `c\d`, `e$$`, "g`h"},
		// Escapes as `docker compose config` splits them.
		`"a\nb" "c\td" "e\qf" "g\'h"`:  {"a\nb", "c\td", "eqf", "g'h"},
		`x\ny x\ty x\ry x\qy x\\ny`:    {"x\ny", "x\ty", "xry", "xqy", `x\ny`},
		"'a\\nb'":                      {`a\nb`},
		"\"line one\nline two\"":       {"line one\nline two"},
		"'a\nb' c":                     {"a\nb", "c"},
		`echo $$HOME`:                  {"echo", "$$HOME"},
		`echo "$$HOME" '$$'`:           {"echo", "$$HOME", "$$"},
		`echo $`:                       {"echo", "$$"},
		`echo $ 1`:                     {"echo", "$$", "1"},
		`echo "cost: $5"`:              {"echo", "cost: $$5"},
		`echo "${A}" '${B:-x y}' "$C"`: {"echo", "${A}", "${B:-x y}", "$C"},
		`x "pre${A:-${B}}post"`:        {"x", "pre${A:-${B}}post"},
		`a * ? ~ # ! {} [x] =`:         {"a", "*", "?", "~", "#", "!", "{}", "[x]", "="},
	} {
		got, err := splitShellCommand(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		``, `   `, `'unbalanced`, `"unbalanced`, `a "b`, `trailing \`, `a ; b`, `a && b`, `a | b`, `a > f`, `a < f`, `(a)`, `a & b`, "a `b`",
		`echo $HOME`, `echo ${HOME}`, `echo ${HOME:-x}`, `echo x$HOME`, `echo "\$HOME"`, `echo \$HOME`, `echo "${A"`, `echo "$A$"; x`,
	} {
		if got, err := splitShellCommand(in); err == nil {
			t.Errorf("%q accepted as %q", in, got)
		} else if in != "" && strings.TrimSpace(in) != "" && strings.Contains(err.Error(), strings.TrimSpace(in)) {
			t.Errorf("%q: error echoes input: %v", in, err)
		}
	}
}

func TestShellFormCommandConversion(t *testing.T) {
	out, err := convertService(t, "    command: sh -c \"echo ${GREETING:-hello world}\" 'a b'\n")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `command = List("sh", "-c", "echo \((let (v0 = read?("env:GREETING")) if (v0 == null || v0.isEmpty) "hello world" else v0))", "a b")`) {
		t.Errorf("unexpected command:\n%s", out)
	}
	list, _ := convertService(t, "    command: [sh, -c, \"echo ${GREETING:-hello world}\", a b]\n")
	if list != out {
		t.Errorf("shell form differs from the list form:\n%s\n%s", out, list)
	}
	for name, body := range map[string]string{
		"entrypoint string":      "entrypoint: run\n    command: [a]",
		"unquoted interpolation": "command: run ${X}",
		"empty":                  `command: ""`,
		"first word empty":       `command: '"" a'`,
		"metacharacter":          `command: a; b`,
		"unbalanced":             `command: a "b`,
		"bad interpolation":      `command: "a \"${1X}\""`,
		"command int":            `command: 5`,
	} {
		if _, err := convertService(t, "    "+body+"\n"); err == nil || !strings.Contains(err.Error(), "compose line") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestProcessFieldsEvaluateInSchema(t *testing.T) {
	if _, err := exec.LookPath("pkl"); err != nil {
		t.Skip("pkl unavailable")
	}
	schema, err := filepath.Abs("../../dill.pkl")
	if err != nil {
		t.Fatal(err)
	}
	out, err := Convert(strings.NewReader(`services:
  a:
    image: nginx
    read_only: true
    group_add: ['65532', video]
    platform: linux/arm64
    working_dir: /app
    extra_hosts: {db: '10.0.0.1', gw: host-gateway}
    logging: {driver: local, options: {max-size: 10m, max-file: 3, compress: "true"}}
    tmpfs: ['/run:size=64m,mode=1777,exec', /tmp]
    command: sh -c 'echo "a b"'
`), schema)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "compose.pkl")
	if err := os.WriteFile(path, out, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(context.Background(), path)
	if err != nil {
		t.Fatalf("generated module failed to load: %v\n%s", err, out)
	}
	s := cfg.Services["a"]
	if !s.ReadOnlyRootFilesystem || !reflect.DeepEqual(s.NormalizedGroups(), []string{"65532", "video"}) || s.Platform != "linux/arm64" || s.WorkingDir != "/app" ||
		len(s.ExtraHosts) != 2 || *s.Logging.MaxSize != 10_000_000 || *s.Logging.MaxFile != 3 || !*s.Logging.Compress ||
		!reflect.DeepEqual(s.Command, []string{"sh", "-c", `echo "a b"`}) {
		t.Fatalf("decoded %+v\n%s", s, out)
	}
	vols, _ := s.NormalizedVolumes()
	if o := vols[0].Tmpfs; o.Size != 64<<20 || *o.Mode != 0o1777 || o.NoExec || !o.NoSuid || !o.NoDev || !vols[1].Tmpfs.IsDefault() {
		t.Fatalf("tmpfs %+v %+v", vols[0].Tmpfs, vols[1].Tmpfs)
	}
}
