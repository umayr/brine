package agentcmd

// The secrets routes write and remove managed secret files in process, and ask
// Dill what a staged project needs and whether its files are usable. A value is never logged, journaled or
// repeated in a response.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/umayr/dill/internal/preflight"
	"github.com/umayr/dill/internal/secretfiles"
)

const (
	secretsWritePath        = "/v1/secrets/write"
	secretsRemovePath       = "/v1/secrets/remove"
	secretsRequirementsPath = "/v1/secrets/requirements"
	secretsStatusPath       = "/v1/secrets/status"

	// Room for a 64 KiB value in base64 with its JSON envelope.
	secretsBodyLimit = 96 << 10
)

type secretsReport func(ctx context.Context, path, stack string) ([]byte, error)

type secretsEndpoint struct {
	root   secretfiles.Root
	stages verifiedStage
	// requirements returns the JSON of `dill secrets requirements`, or the
	// secretfiles.Error it refused with.
	requirements secretsReport
	// status is the same for `dill secrets status`, without the paths.
	status secretsReport
	slot   chan struct{}
}

func (h *secretsEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case secretsWritePath:
		h.write(w, r)
	case secretsRemovePath:
		h.remove(w, r)
	case secretsRequirementsPath:
		h.serveReport(w, r, h.requirements)
	case secretsStatusPath:
		h.serveReport(w, r, h.status)
	default:
		http.NotFound(w, r)
	}
}

func secretsReply(w http.ResponseWriter, code int, field, value string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{field: value})
}

func secretsRefuse(w http.ResponseWriter, err error) {
	var reason secretfiles.Error
	errors.As(err, &reason)
	switch reason {
	case secretfiles.External:
		secretsReply(w, http.StatusConflict, "error", string(reason))
	case secretfiles.InvalidRequest:
		secretsReply(w, http.StatusBadRequest, "error", string(reason))
	default:
		secretsReply(w, http.StatusServiceUnavailable, "error", string(secretfiles.Unavailable))
	}
}

// secretsFields reads an object with exactly the named fields, each once.
func secretsFields(w http.ResponseWriter, r *http.Request, names ...string) (map[string]json.RawMessage, bool) {
	if len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Type") != "application/json" || r.URL.RawQuery != "" {
		return nil, false
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, secretsBodyLimit))
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	if first, err := dec.Token(); err != nil || first != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage, len(names))
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		_, duplicate := fields[name]
		var value json.RawMessage
		if err != nil || !ok || duplicate || dec.Decode(&value) != nil || string(value) == "null" {
			return nil, false
		}
		fields[name] = value
	}
	if last, err := dec.Token(); err != nil || last != json.Delim('}') || dec.Decode(new(any)) != io.EOF || len(fields) != len(names) {
		return nil, false
	}
	for _, name := range names {
		if _, ok := fields[name]; !ok {
			return nil, false
		}
	}
	return fields, true
}

func decodeFields(fields map[string]json.RawMessage, targets map[string]any) bool {
	for name, target := range targets {
		if json.Unmarshal(fields[name], target) != nil {
			return false
		}
	}
	return true
}

func (h *secretsEndpoint) write(w http.ResponseWriter, r *http.Request) {
	var stack, name, mode, encoded string
	var grant secretfiles.Grant
	fields, ok := secretsFields(w, r, "stack", "name", "uid", "gid", "mode", "value")
	if !ok || !decodeFields(fields, map[string]any{"stack": &stack, "name": &name, "uid": &grant.UID, "gid": &grant.GID, "mode": &mode, "value": &encoded}) {
		secretsRefuse(w, secretfiles.InvalidRequest)
		return
	}
	switch mode {
	case "0400":
		grant.Mode = 0400
	case "0440":
		grant.Mode = 0440
	}
	value, err := base64.StdEncoding.Strict().DecodeString(encoded)
	defer clear(value)
	if err != nil {
		secretsRefuse(w, secretfiles.InvalidRequest)
		return
	}
	// Write validates the names, the grant and the size.
	if err := h.root.Write(stack, name, grant, value); err != nil {
		secretsRefuse(w, err)
		return
	}
	secretsReply(w, http.StatusOK, "status", "written")
}

func (h *secretsEndpoint) remove(w http.ResponseWriter, r *http.Request) {
	var stack, name string
	fields, ok := secretsFields(w, r, "stack", "name")
	if !ok || !decodeFields(fields, map[string]any{"stack": &stack, "name": &name}) {
		secretsRefuse(w, secretfiles.InvalidRequest)
		return
	}
	removed, err := h.root.Remove(stack, name)
	switch {
	case err != nil:
		secretsRefuse(w, err)
	case removed:
		secretsReply(w, http.StatusOK, "status", "removed")
	default:
		secretsReply(w, http.StatusOK, "status", "absent")
	}
}

// serveReport answers a question about a verified staged snapshot.
func (h *secretsEndpoint) serveReport(w http.ResponseWriter, r *http.Request, report secretsReport) {
	fields, ok := deploymentFields(w, r, "stack", "stageId", "manifestSha256")
	if !ok || !validApplyID(fields["stageId"]) || !preflight.ValidDigest("sha256:"+fields["manifestSha256"]) || !validDeployStack(fields["stack"]) {
		secretsRefuse(w, secretfiles.InvalidRequest)
		return
	}
	select {
	case h.slot <- struct{}{}:
		defer func() { <-h.slot }()
	default:
		secretsRefuse(w, secretfiles.Unavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var result []byte
	err := h.stages.WithVerifiedEntrypoint(ctx, fields["stageId"], fields["manifestSha256"], func(path string) error {
		var err error
		result, err = report(ctx, path, fields["stack"])
		return err
	})
	if err != nil || ctx.Err() != nil {
		secretsRefuse(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(result)
}

// secretEntry is one secret in a report. Managed and Status are only set by
// `dill secrets status`, whose Path is read and not passed on.
type secretEntry struct {
	Name    string `json:"name"`
	UID     int64  `json:"uid"`
	GID     int64  `json:"gid"`
	Mode    string `json:"mode"`
	Path    string `json:"path,omitempty"`
	Managed *bool  `json:"managed,omitempty"`
	Status  string `json:"status,omitempty"`
}

// cliSecretReport runs `dill secrets requirements` or `status` on a staged
// project.
func cliSecretReport(command, executable, pkl string, envs *stackEnvs) secretsReport {
	// Neither computes a digest, so their evaluation gets no key.
	var keyless stackEnvs
	if envs != nil {
		keyless = *envs
		keyless.digestKey = ""
	}
	return func(ctx context.Context, path, stack string) ([]byte, error) {
		env, err := keyless.child(stack, pklEnv(pkl, path))
		if err != nil {
			return nil, secretfiles.Unavailable
		}
		cmd := exec.CommandContext(ctx, executable, "secrets", command, "-f", path, "-p", stack)
		cmd.Dir = filepath.Dir(path)
		cmd.Env = env
		cmd.WaitDelay = 2 * time.Second
		var out limitedPreviewOutput
		cmd.Stdout = &out
		cmd.Stderr = io.Discard
		runErr := cmd.Run()
		type reply struct {
			Contract string            `json:"contract"`
			Secrets  *[]secretEntry    `json:"secrets,omitempty"`
			Error    secretfiles.Error `json:"error,omitempty"`
		}
		var result reply
		dec := json.NewDecoder(bytes.NewReader(out.buf.Bytes()))
		dec.DisallowUnknownFields()
		if dec.Decode(&result) != nil || dec.Decode(new(any)) != io.EOF || result.Contract != secretfiles.Contract {
			return nil, secretfiles.Unavailable
		}
		if runErr != nil && result.Error != "" {
			return nil, result.Error
		}
		if runErr != nil || result.Error != "" || result.Secrets == nil {
			return nil, secretfiles.Unavailable
		}
		for i := range *result.Secrets {
			(*result.Secrets)[i].Path = ""
		}
		body, err := json.Marshal(result)
		if err != nil {
			return nil, secretfiles.Unavailable
		}
		return append(body, '\n'), nil
	}
}
