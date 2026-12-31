package store

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// engineNetworks are names Docker and Podman keep for networks of their own.
// A stack's network has its name.
var engineNetworks = []string{"bridge", "default", "host", "none"}

var (
	stackNameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	recipeSlugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
)

// ValidateStackName is the one rule for a stack's name, in Brine and in its
// agent. It rejects names that could escape the stacks directory or collide
// with reserved path components: stack names become directory names, so this is
// a security boundary, not just input hygiene.
func ValidateStackName(name string) error {
	if name == "" {
		return errors.New("stack name is required")
	}
	if len(name) > 63 {
		return fmt.Errorf("invalid stack name %q: must be at most 63 characters", name)
	}
	if !stackNameRe.MatchString(name) {
		return fmt.Errorf("invalid stack name %q: use lowercase letters, digits, '-' or '_', starting with a letter or digit", name)
	}
	if !filepath.IsLocal(name) {
		return fmt.Errorf("invalid stack name %q: must be a local path component", name)
	}
	return nil
}

// ValidateNewStackName is ValidateStackName for a stack that is being made. One
// that has an engine's name already is still read, changed and removed.
func ValidateNewStackName(name string) error {
	if slices.Contains(engineNetworks, name) {
		return fmt.Errorf("invalid stack name %q: Docker and Podman use it for a network of their own", name)
	}
	return ValidateStackName(name)
}

// validateFilename ensures a filename is a safe .pkl filename with no path
// separators or traversal components.
func validateFilename(filename string) error {
	if filename == "" {
		return errors.New("filename cannot be empty")
	}
	if !strings.HasSuffix(filename, ".pkl") {
		return fmt.Errorf("filename must end in .pkl")
	}
	if strings.ContainsAny(filename, `/\`) {
		return fmt.Errorf("filename must not contain path separators")
	}
	if filename == "." || filename == ".." || !filepath.IsLocal(filename) {
		return fmt.Errorf("filename must be a local filename")
	}
	if filepath.Base(filename) != filename {
		return fmt.Errorf("filename must not contain a directory component")
	}
	return nil
}

// A workspace stack's folder is also its retained source (see the source
// history): the same names, count and size bound what the editor may keep there.
const (
	maxSourceSize  = 4 << 20
	maxSourceFiles = 128
)

var sourceComponent = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._ -]{0,127}$`)

// maxKeptDepth and maxKeptPath bound a kept file's path: at most this many
// components, and this many bytes in all.
const (
	maxKeptDepth = 8
	maxKeptPath  = 255
)

// validateSourceFilename ensures a filename is a path a workspace stack may
// keep: a bound config such as nginx.conf, or one below a folder such as
// conf/nginx.conf. Every component is a plain name; there is no "." or "..", no
// absolute path and no more than maxKeptDepth components. A Pkl file is not
// kept this way: modules below the top level are found, not recorded. meta.json
// is the stack's own metadata, reserved at the top level in any case, and a name
// starting with a dot is never listed or retained.
func validateSourceFilename(filename string) error {
	if strings.EqualFold(filename, "meta.json") {
		return errors.New("filename is reserved")
	}
	if len(filename) > maxKeptPath {
		return fmt.Errorf("a path of at most %d bytes", maxKeptPath)
	}
	parts := strings.Split(filename, "/")
	if len(parts) > maxKeptDepth {
		return fmt.Errorf("a path of at most %d components", maxKeptDepth)
	}
	for _, part := range parts {
		if !sourceComponent.MatchString(part) || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return errors.New("each part of a filename must be a plain name of letters, digits, '.', '_', '-' or spaces, starting with a letter or digit")
		}
	}
	if len(parts) > 1 && isPklName(parts[len(parts)-1]) {
		return errors.New("a Pkl file below the top level is found by Brine, not written here")
	}
	return nil
}

// validateFilenameFor is the filename rule for a stack's files: a Pkl file at
// the top level, or a plain file name, with folders. A Git stack also refuses a
// name that looks like a secret, which a push would refuse.
func validateFilenameFor(stack *Stack, filename string) error {
	if stack != nil && stack.Git != nil {
		return ValidateGitFile(filename)
	}
	if validateFilename(filename) == nil {
		return nil
	}
	return validateSourceFilename(filename)
}

// isPklName is a Pkl file, which is always part of a workspace stack's source:
// a .pkl file, or the PklProject that names its dependencies.
func isPklName(name string) bool { return strings.HasSuffix(name, ".pkl") || name == "PklProject" }

// ValidateGitFile is the rule for a file the editor writes in a Git stack's
// folder.
func ValidateGitFile(filename string) error {
	if validateFilename(filename) != nil {
		if err := validateSourceFilename(filename); err != nil {
			return err
		}
	}
	if LooksSecret(filename) {
		return SecretName(filename)
	}
	return nil
}

// secretName matches the names that files holding keys and passwords commonly
// have. Contents are not read.
var secretName = regexp.MustCompile(`(?i)^(\.env(\..+)?|.+\.env|.+\.(pem|key|p12|pfx|jks|keystore)|id_(rsa|dsa|ecdsa|ed25519)|\.htpasswd|\.netrc)$`)

// LooksSecret reports whether a file's name says it holds keys or passwords. A
// name marked as an example does not.
func LooksSecret(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".example", ".sample", ".template":
		return false
	}
	return secretName.MatchString(path.Base(name))
}

// SecretName is why a file that looks like a secret is not committed.
func SecretName(name string) error {
	return fmt.Errorf("%s: the name says it holds keys or passwords, so it is not committed", name)
}

// IsPklFile reports whether a stack file is Pkl, which Dill validates and
// formats, and not a plain file the stack binds.
func IsPklFile(name string) bool { return isPklName(name) }

// kept reports whether a plain file is one the stack's source includes.
func (s *Stack) kept(name string) bool { return slices.Contains(s.SourceFiles, name) }

// EditorFiles names the files the editor made in a Git stack's folder and has
// not deleted, from the top of the checkout.
func (s *Stack) EditorFiles() []string {
	var files []string
	for _, name := range s.SourceFiles {
		files = append(files, path.Join(s.Git.Folder, name))
	}
	return files
}

// keep records a plain file as part of the stack's source; drop forgets it.
func (s *Stack) keep(name string) {
	if !s.kept(name) {
		s.SourceFiles = append(s.SourceFiles, name)
		slices.Sort(s.SourceFiles)
	}
}
func (s *Stack) drop(name string) {
	s.SourceFiles = slices.DeleteFunc(s.SourceFiles, func(n string) bool { return n == name })
	if len(s.SourceFiles) == 0 {
		s.SourceFiles = nil
	}
}

// validateFolder ensures a git subfolder is a relative path that stays inside
// the cloned repository. An empty folder means the repository root.
func validateFolder(folder string) error {
	if folder == "" {
		return nil
	}
	if filepath.IsAbs(folder) || !filepath.IsLocal(folder) {
		return fmt.Errorf("invalid folder %q: must be a relative path inside the repository", folder)
	}
	clean := filepath.Clean(folder)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("invalid folder %q: must not escape the repository", folder)
	}
	return nil
}

func validateRecipeSlug(slug string) error {
	if slug == "" {
		return errors.New("recipe slug is required")
	}
	if !recipeSlugRe.MatchString(slug) {
		return fmt.Errorf("invalid recipe slug %q", slug)
	}
	return nil
}

// writeFilePrivate replaces a file whole, with owner-only permissions,
// tightening the mode of a pre-existing file as well.
func writeFilePrivate(path string, data []byte) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := writeWorkspaceFile(int(dir.Fd()), filepath.Base(path), data); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// mkdirPrivate creates a directory tree with owner-only permissions and
// tightens the mode of the leaf directory.
func mkdirPrivate(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	return os.Chmod(path, 0o700)
}

// ValidateProposedFile is the rule for a file someone proposes for a workspace
// stack: the names the editor takes, without PklProject, which decides what is
// downloaded, and the image lock beside it.
func ValidateProposedFile(filename string) error {
	switch path.Base(filename) {
	case "PklProject", "PklProject.deps.json", "dill.lock":
		return errors.New("only a person changes it")
	}
	return validateFilenameFor(nil, filename)
}
