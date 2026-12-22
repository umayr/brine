package agentcmd

// The secrets routes write, remove and check secret files in process, and ask
// Dill what a staged project needs. A value is never logged, journaled or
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

	"github.com/umayr/brine/dill/internal/preflight"
	"github.com/umayr/brine/dill/internal/secretfiles"
)

const (
	secretsWritePath        = "/v1/secrets/write"
	secretsRemovePath       = "/v1/secrets/remove"
	secretsRequirementsPath = "/v1/secrets/requirements"
	secretsStatusPath       = "/v1/secrets/status"

	secretsStatusLimit = 256

	// Room for a 64 KiB value in base64 with its JSON envelope.
	secretsBodyLimit = 96 << 10
)

type secretsEndpoint struct {
	root   secretfiles.Root
	stages verifiedStage
	// requirements returns the JSON of `dill secrets requirements`, or the
	// secretfiles.Error it refused with.
	requirements func(ctx context.Context, path, stack string) ([]byte, error)
	slot         chan struct{}
}

func (h *secretsEndpoint) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case secretsWritePath:
		h.write(w, r)
	case secretsRemovePath:
		h.remove(w, r)
	case secretsRequirementsPath:
		h.serveRequirements(w, r)
	case secretsStatusPath:
		h.status(w, r)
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
	grant.Mode = secretMode(mode)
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

// status checks the files of the grants the caller names. It evaluates
// nothing, so it also answers for operations that have no staged source.
func (h *secretsEndpoint) status(w http.ResponseWriter, r *http.Request) {
	type entry struct {
		Name    string `json:"name"`
		UID     *int64 `json:"uid"`
		GID     *int64 `json:"gid"`
		Mode    string `json:"mode"`
		Managed bool   `json:"managed"`
		Status  string `json:"status"`
	}
	var stack string
	var raw []json.RawMessage
	fields, ok := secretsFields(w, r, "stack", "secrets")
	if !ok || !decodeFields(fields, map[string]any{"stack": &stack, "secrets": &raw}) || len(raw) > secretsStatusLimit || !validSecretStack(h.root, stack) {
		secretsRefuse(w, secretfiles.InvalidRequest)
		return
	}
	entries := make([]entry, len(raw))
	seen := map[string]bool{}
	for i, item := range raw {
		var requested struct {
			Name string `json:"name"`
			UID  *int64 `json:"uid"`
			GID  *int64 `json:"gid"`
			Mode string `json:"mode"`
		}
		dec := json.NewDecoder(bytes.NewReader(item))
		dec.DisallowUnknownFields()
		if dec.Decode(&requested) != nil || requested.UID == nil || requested.GID == nil || seen[requested.Name] {
			secretsRefuse(w, secretfiles.InvalidRequest)
			return
		}
		seen[requested.Name] = true
		grant := secretfiles.Grant{UID: *requested.UID, GID: *requested.GID, Mode: secretMode(requested.Mode)}
		// Inspect validates the names and the grant.
		managed, err := h.root.Inspect(stack, requested.Name, grant)
		status := "present"
		if err != nil {
			var reason secretfiles.Error
			if !errors.As(err, &reason) {
				reason = secretfiles.Unavailable
			}
			if reason == secretfiles.InvalidRequest {
				secretsRefuse(w, reason)
				return
			}
			status = string(reason)
		}
		entries[i] = entry{requested.Name, requested.UID, requested.GID, requested.Mode, managed, status}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"contract": secretfiles.Contract, "secrets": entries})
}

func validSecretStack(root secretfiles.Root, stack string) bool {
	_, err := root.Path(stack, "a")
	return err == nil
}

// secretMode is zero, which no grant allows, for anything but the two modes.
func secretMode(mode string) int64 {
	switch mode {
	case "0400":
		return 0400
	case "0440":
		return 0440
	}
	return 0
}

func (h *secretsEndpoint) serveRequirements(w http.ResponseWriter, r *http.Request) {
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
		result, err = h.requirements(ctx, path, fields["stack"])
		return err
	})
	if err != nil || ctx.Err() != nil {
		secretsRefuse(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(result)
}

func cliSecretRequirements(executable, pkl string, envs *stackEnvs) func(context.Context, string, string) ([]byte, error) {
	// Listing requirements computes no digest, so its evaluation gets no key.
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
		cmd := exec.CommandContext(ctx, executable, "secrets", "requirements", "-f", path, "-p", stack)
		cmd.Dir = filepath.Dir(path)
		cmd.Env = env
		cmd.WaitDelay = 2 * time.Second
		var out limitedPreviewOutput
		cmd.Stdout = &out
		cmd.Stderr = io.Discard
		runErr := cmd.Run()
		var result struct {
			Contract string             `json:"contract"`
			Secrets  *[]json.RawMessage `json:"secrets"`
			Error    secretfiles.Error  `json:"error"`
		}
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
		return out.buf.Bytes(), nil
	}
}
