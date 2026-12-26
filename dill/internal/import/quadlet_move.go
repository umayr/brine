package importer

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// Quadlet is what a conversion of Quadlet files says beside the recipe.
type Quadlet struct {
	// Units are the systemd units that own the containers, and Files the files
	// they are made from, as full paths on the host. Both are set only for a
	// stack that already runs, and are what [QuadletStop] takes.
	Units, Files []string
	// Lacks are what the recipe needs and does not have, such as a mounted
	// secret; a note says how to add each.
	Lacks []string
}

// Only what needs no quoting goes into the command.
var (
	plainUnit = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@-]{0,199}\.service$`)
	plainFile = regexp.MustCompile(`^(/[A-Za-z0-9_.@+-]+)+/[A-Za-z0-9_][A-Za-z0-9_.@-]*\.(container|pod|kube)$`)
)

// systemFolder reports whether systemd of the whole machine reads the folder:
// its units run as root.
func rootQuadletFolder(folder string) bool {
	for _, root := range []string{"/etc/containers/systemd", "/run/containers/systemd", "/usr/share/containers/systemd"} {
		if folder == root {
			return true
		}
		if rest, ok := strings.CutPrefix(folder, root+"/"); ok && rest != "users" && !strings.HasPrefix(rest, "users/") {
			return true
		}
	}
	return false
}

// QuadletStop is the command that stops units and keeps systemd from starting
// them again, to run on the host. A Quadlet unit cannot be disabled, so its
// file is moved away. It is false for names it will not put in a command.
func QuadletStop(units, files []string) (string, bool) {
	if len(units) == 0 || len(files) == 0 || len(units) > MaxQuadletFiles || len(files) > MaxQuadletFiles {
		return "", false
	}
	if slices.ContainsFunc(units, func(u string) bool { return !plainUnit.MatchString(u) }) ||
		slices.ContainsFunc(files, func(f string) bool { return !plainFile.MatchString(f) || path.Clean(f) != f }) {
		return "", false
	}
	root := rootQuadletFolder(path.Dir(files[0]))
	if slices.ContainsFunc(files, func(f string) bool { return rootQuadletFolder(path.Dir(f)) != root }) {
		return "", false
	}
	sudo, systemctl, away := "", "systemctl --user", "~/quadlet-old"
	if root {
		sudo, systemctl, away = "sudo ", "sudo systemctl", "/root/quadlet-old"
	}
	return systemctl + " stop " + strings.Join(units, " ") +
		" && " + sudo + "mkdir -p " + away +
		" && " + sudo + "mv " + strings.Join(files, " ") + " " + away + "/" +
		" && " + systemctl + " daemon-reload", true
}
