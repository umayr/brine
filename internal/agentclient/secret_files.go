package agentclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"
)

const secretsPrefix = "/v1/secrets/"

var (
	ErrSecretFileExternal = errors.New("target refused: external secret file")
	ErrSecretFileInvalid  = errors.New("target refused the secret file request")
)

// SecretFilesSupported reports whether the target advertises the contract.
func (c *Client) SecretFilesSupported(ctx context.Context, epoch, contract string) (bool, error) {
	body, err := c.capabilityDocument(ctx, epoch)
	if err != nil {
		return false, err
	}
	if _, err := parseCapabilities(body); err != nil {
		return false, err
	}
	var doc struct {
		SecretFiles string `json:"secrets"`
	}
	if json.Unmarshal(body, &doc) != nil {
		return false, ErrProtocol
	}
	return doc.SecretFiles == contract, nil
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

func (c *Client) secretFile(ctx context.Context, epoch, action string, body []byte, accepted ...string) error {
	session, err := c.httpsSession(epoch)
	if ctx == nil || err != nil {
		return ErrProtocol
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	stop := context.AfterFunc(session, cancel)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+secretsPrefix+action, bytes.NewReader(body))
	if err != nil {
		return ErrProtocol
	}
	req.Header.Set("Content-Type", "application/json")
	req.GetBody = nil
	resp, err := c.do(req)
	if err != nil {
		return ErrProtocol
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	var reply struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if err != nil || len(raw) > 4096 || resp.Header.Get("Content-Type") != "application/json" || json.Unmarshal(raw, &reply) != nil {
		return ErrProtocol
	}
	if resp.StatusCode == http.StatusOK {
		for _, status := range accepted {
			if reply.Status == status {
				return nil
			}
		}
		return ErrProtocol
	}
	switch {
	case resp.StatusCode == http.StatusConflict && reply.Error == "external":
		return ErrSecretFileExternal
	case resp.StatusCode == http.StatusBadRequest && reply.Error == "invalid_request":
		return ErrSecretFileInvalid
	}
	return ErrProtocol
}
