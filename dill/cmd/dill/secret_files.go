package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

type secretFileEntry struct {
	Name    string `json:"name"`
	UID     int64  `json:"uid"`
	GID     int64  `json:"gid"`
	Mode    string `json:"mode"`
	Path    string `json:"path,omitempty"`
	Managed *bool  `json:"managed,omitempty"`
	Status  string `json:"status,omitempty"`
}

type secretFileResult struct {
	Contract string             `json:"contract"`
	Secrets  *[]secretFileEntry `json:"secrets,omitempty"`
	Status   string             `json:"status,omitempty"`
	Error    string             `json:"error,omitempty"`
}

// Fixed, so that a mistyped argument (possibly a value) is never repeated.
var (
	errSecretFilesUsage  = usageError{"usage: dill secrets requirements|status|write|remove -p STACK [flags]"}
	errSecretFilesAction = usageError{"unknown command: dill secrets takes requirements, status, write or remove"}
	errSecretFilesDryRun = usageError{"dill secrets write and remove take no --dry-run"}
	errSecretFilesWrite  = usageError{"dill secrets write needs --name, --uid, --gid and --mode (0400 or 0440), as `dill secrets requirements` lists them"}
)

// runSecretFiles is machine-facing: apart from usage errors it prints one JSON
// object, and it never repeats values or evaluator diagnostics.
func runSecretFiles(ctx context.Context, opts commandOptions, args []string, in io.Reader, out io.Writer) error {
	result, err := secretFiles(ctx, opts, args, in)
	if _, ok := errors.AsType[usageError](err); ok {
		return err
	}
	if err != nil {
		var code secretfiles.Error
		if !errors.As(err, &code) {
			code = secretfiles.Unavailable
		}
		result = secretFileResult{Error: string(code)}
	}
	result.Contract = secretfiles.Contract
	if json.NewEncoder(out).Encode(result) != nil || err != nil {
		return protocolExit{1}
	}
	return nil
}

func secretFiles(ctx context.Context, opts commandOptions, args []string, in io.Reader) (secretFileResult, error) {
	var none secretFileResult
	if len(args) == 0 {
		return none, errSecretFilesAction
	}
	command := args[0]
	fs := flag.NewFlagSet("secrets", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	addStackFlags(fs, &opts)
	dir, envFile, name, uid, gid, mode := os.Getenv(secretfiles.RootEnv), "", "", "", "", ""
	if dir == "" {
		dir = secretfiles.DefaultRoot
	}
	switch command {
	case "requirements", "status":
		addFileFlag(fs, &opts)
		fs.StringVar(&envFile, "env-file", "", "")
	case "write":
		fs.StringVar(&uid, "uid", "", "")
		fs.StringVar(&gid, "gid", "", "")
		fs.StringVar(&mode, "mode", "", "")
		fs.StringVar(&name, "name", "", "")
	case "remove":
		fs.StringVar(&name, "name", "", "")
	default:
		return none, errSecretFilesAction
	}
	if opts.DryRun && (command == "write" || command == "remove") {
		return none, errSecretFilesDryRun
	}
	if command != "requirements" {
		fs.StringVar(&dir, "secrets-dir", dir, "")
	}
	if fs.Parse(args[1:]) != nil || fs.NArg() != 0 {
		return none, errSecretFilesUsage
	}
	if command == "write" && (name == "" || uid == "" || gid == "" || mode == "") {
		return none, errSecretFilesWrite
	}
	if config.ValidateSecretStackName(opts.StackName) != nil {
		return none, secretfiles.InvalidRequest
	}
	var root secretfiles.Root
	if command != "requirements" {
		var err error
		if root, err = secretfiles.NewRoot(dir); err != nil {
			return none, err
		}
	}

	switch command {
	case "write":
		var grant secretfiles.Grant
		var err error
		if grant.UID, err = strconv.ParseInt(uid, 10, 32); err != nil {
			return none, secretfiles.InvalidRequest
		}
		if grant.GID, err = strconv.ParseInt(gid, 10, 32); err != nil {
			return none, secretfiles.InvalidRequest
		}
		switch mode {
		case "0400":
			grant.Mode = 0400
		case "0440":
			grant.Mode = 0440
		default:
			return none, secretfiles.InvalidRequest
		}
		value, err := io.ReadAll(io.LimitReader(in, secretfiles.MaxSize+1))
		defer clear(value)
		if err != nil {
			return none, secretfiles.Unavailable
		}
		if err := root.Write(opts.StackName, name, grant, value); err != nil {
			return none, err
		}
		return secretFileResult{Status: "written"}, nil
	case "remove":
		removed, err := root.Remove(opts.StackName, name)
		if err != nil {
			return none, err
		}
		if !removed {
			return secretFileResult{Status: "absent"}, nil
		}
		return secretFileResult{Status: "removed"}, nil
	}

	if envFile != "" {
		if err := loadEnvFile(envFile); err != nil {
			return none, secretfiles.Unavailable
		}
	}
	cfg, err := configLoader(ctx, opts.ConfigFile, true)
	if err != nil {
		return none, secretfiles.Unavailable
	}
	if cfg.Name != "" && cfg.Name != opts.StackName {
		return none, secretfiles.InvalidRequest
	}
	entries := []secretFileEntry{}
	for _, req := range secretfiles.Requirements(cfg) {
		entry := secretFileEntry{Name: req.Name, UID: req.Grant.UID, GID: req.Grant.GID, Mode: fmt.Sprintf("%04o", req.Grant.Mode)}
		if command == "requirements" {
			if req.Conflict {
				return none, secretfiles.InvalidRequest
			}
		} else {
			if entry.Path, err = root.Path(opts.StackName, req.Name); err != nil {
				return none, err
			}
			managed, err := root.Inspect(opts.StackName, req.Name, req.Grant)
			entry.Managed, entry.Status = &managed, "present"
			if req.Conflict {
				entry.Status = string(secretfiles.ConflictingGrants)
			} else if err != nil {
				entry.Status = err.Error()
			}
		}
		entries = append(entries, entry)
	}
	return secretFileResult{Secrets: &entries}, nil
}
