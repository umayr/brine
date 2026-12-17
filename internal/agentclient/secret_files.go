package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"slices"
	"time"
)

const secretsPrefix = "/v1/secrets/"

var (
	ErrSecretFileExternal = errors.New("target refused: external secret file")
	ErrSecretFileInvalid  = errors.New("target refused the secret file request")
)

// SecretFilesSupported reports whether the target's secrets grant is enabled.
func (c *Client) SecretFilesSupported(ctx context.Context, epoch string) (bool, error) {
	grants, err := c.Capabilities(ctx, epoch)
	if err != nil {
		return false, err
	}
	return slices.Contains(grants, "deployment.secrets"), nil
}

// WriteSecretFile sends one value to the target's secret file writer.
func (c *Client) WriteSecretFile(ctx context.Context, epoch, stack, name string, uid, gid uint32, mode string, value []byte) error {
	body, err := json.Marshal(struct {
		Stack string `json:"stack"`
		Name  string `json:"name"`
		UID   uint32 `json:"uid"`
		GID   uint32 `json:"gid"`
		Mode  string `json:"mode"`
		Value []byte `json:"value"`
	}{stack, name, uid, gid, mode, value})
	if err != nil {
		return ErrProtocol
	}
	defer clear(body)
	return c.secretFile(ctx, epoch, "write", body, "written")
}

// RemoveSecretFile removes one managed file from the target.
func (c *Client) RemoveSecretFile(ctx context.Context, epoch, stack, name string) error {
	body, err := json.Marshal(map[string]string{"stack": stack, "name": name})
	if err != nil {
		return ErrProtocol
	}
	return c.secretFile(ctx, epoch, "remove", body, "removed", "absent")
}

// SecretRequirement is how the target says one declared secret file must look.
type SecretRequirement struct {
	Name string `json:"name"`
	UID  uint32 `json:"uid"`
	GID  uint32 `json:"gid"`
	Mode string `json:"mode"`
}

// SecretRequirements asks the target to evaluate a staged snapshot, so remote
// source is never evaluated on this host.
func (c *Client) SecretRequirements(ctx context.Context, epoch, contract, stack, stageID, manifestSHA256 string) ([]SecretRequirement, error) {
	body, err := json.Marshal(map[string]string{"stack": stack, "stageId": stageID, "manifestSha256": manifestSHA256})
	if err != nil {
		return nil, ErrProtocol
	}
	code, raw, err := c.secretCall(ctx, epoch, "requirements", body, 1<<20, time.Minute)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Contract string              `json:"contract"`
		Secrets  []SecretRequirement `json:"secrets"`
		Error    string              `json:"error"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return nil, ErrProtocol
	}
	if code == http.StatusBadRequest && reply.Error == "invalid_request" {
		return nil, ErrSecretFileInvalid
	}
	if code != http.StatusOK || reply.Contract != contract || reply.Secrets == nil {
		return nil, ErrProtocol
	}
	return reply.Secrets, nil
}

// SecretStatus is the target's report on one declared secret file.
type SecretStatus struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "present" or a reason code
}

// SecretFileStatus asks the target to inspect files against the given grants.
// An agent without the route answers with an error.
func (c *Client) SecretFileStatus(ctx context.Context, epoch, contract, stack string, grants []SecretRequirement) ([]SecretStatus, error) {
	body, err := json.Marshal(struct {
		Stack   string              `json:"stack"`
		Secrets []SecretRequirement `json:"secrets"`
	}{stack, grants})
	if err != nil {
		return nil, ErrProtocol
	}
	code, raw, err := c.secretCall(ctx, epoch, "status", body, 1<<20, 30*time.Second)
	if err != nil {
		return nil, err
	}
	var reply struct {
		Contract string         `json:"contract"`
		Secrets  []SecretStatus `json:"secrets"`
	}
	if code != http.StatusOK || json.Unmarshal(raw, &reply) != nil || reply.Contract != contract || reply.Secrets == nil {
		return nil, ErrProtocol
	}
	return reply.Secrets, nil
}

// secretCall posts one JSON request and returns a bounded JSON reply.
func (c *Client) secretCall(ctx context.Context, epoch, action string, body []byte, limit int64, timeout time.Duration) (int, []byte, error) {
	session, err := c.httpsSession(epoch)
	if ctx == nil || err != nil {
		return 0, nil, ErrProtocol
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stop := context.AfterFunc(session, cancel)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+secretsPrefix+action, bytes.NewReader(body))
	if err != nil {
		return 0, nil, ErrProtocol
	}
	req.Header.Set("Content-Type", "application/json")
	req.GetBody = nil
	resp, err := c.do(req)
	if err != nil {
		return 0, nil, ErrProtocol
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	media, _, mediaErr := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || int64(len(raw)) > limit || mediaErr != nil || media != "application/json" {
		return 0, nil, ErrProtocol
	}
	return resp.StatusCode, raw, nil
}

func (c *Client) secretFile(ctx context.Context, epoch, action string, body []byte, accepted ...string) error {
	code, raw, err := c.secretCall(ctx, epoch, action, body, 4096, 30*time.Second)
	if err != nil {
		return err
	}
	var reply struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if json.Unmarshal(raw, &reply) != nil {
		return ErrProtocol
	}
	if code == http.StatusOK {
		for _, status := range accepted {
			if reply.Status == status {
				return nil
			}
		}
		return ErrProtocol
	}
	switch {
	case code == http.StatusConflict && reply.Error == "external":
		return ErrSecretFileExternal
	case code == http.StatusBadRequest && reply.Error == "invalid_request":
		return ErrSecretFileInvalid
	}
	return ErrProtocol
}
