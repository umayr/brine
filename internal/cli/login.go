package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
)

// login saves where Brine is and a token it takes. The token is never an
// argument, which other programs of the machine can read.
func login(ctx context.Context, c *call) (int, error) {
	var address, token string
	var err error
	if len(c.args) > 0 {
		address = c.args[0]
	} else {
		if c.Terminal {
			fmt.Fprint(c.Err, "Address of Brine (https://…): ")
		}
		if address, err = c.line(ctx); err != nil {
			return 0, notRead("address", err)
		}
	}
	// Refused before the token is asked for.
	if _, err := parseAddress(address, c.insecure); err != nil {
		return 0, err
	}
	if c.Terminal && c.Secret != nil {
		fmt.Fprint(c.Err, "Token (not shown): ")
		token, err = c.Secret(ctx)
	} else {
		token, err = c.line(ctx)
	}
	if err != nil {
		return 0, notRead("token", err)
	}
	if c.client, err = dial(c.Version, address, token, c.insecure); err != nil {
		return 0, err
	}
	actsAs, err := c.check(ctx)
	if err != nil {
		return 0, err
	}
	if err := save(filepath.Join(c.Home, configFile), c.base, c.token); err != nil {
		return 0, &failure{exitFailed, fmt.Sprintf("~/%s could not be written: %v", configFile, err)}
	}
	doc := struct {
		URL    string `json:"url"`
		ActsAs string `json:"acts_as,omitempty"`
	}{c.base, actsAs}
	c.print(doc, func(w io.Writer) {
		fmt.Fprintf(w, "Logged in to %s, saved in ~/%s.\n", safe(c.base), configFile)
		if actsAs == "" {
			fmt.Fprintln(w, "Brine does not say what the token may do.")
		} else {
			fmt.Fprintf(w, "The token acts as: %s.\n", safe(actsAs))
		}
	})
	if c.Getenv("BRINE_URL")+c.Getenv("BRINE_TOKEN")+c.Getenv("BRINE_TOKEN_FILE") != "" {
		fmt.Fprintln(c.Err, "BRINE_URL, BRINE_TOKEN or BRINE_TOKEN_FILE is set, which commands use instead of the saved login.")
	}
	if u, err := parseAddress(c.base, true); err == nil && u.Scheme == "http" && !loopback(u.Hostname()) {
		fmt.Fprintln(c.Err, "Every command needs --insecure-http for this address.")
	}
	return exitDone, nil
}

func notRead(what string, err error) error {
	if errors.Is(err, context.Canceled) {
		return &failure{exitRefused, "interrupted. Nothing was saved"}
	}
	return &failure{exitFailed, "the " + what + " could not be read: " + err.Error()}
}

// check asks Brine whether it takes the token, and what that acts as.
func (c *call) check(ctx context.Context) (actsAs string, err error) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	resp, err := c.do(ctx, http.MethodGet, "/api/stacks", nil)
	var said *answerError
	switch {
	case errors.As(err, &said) && (said.status == http.StatusUnauthorized || said.status == http.StatusForbidden):
		return "", &failure{exitRefused, "Brine did not take the token: " + said.text + ". Nothing was saved"}
	case err != nil:
		return "", &failure{exitFailed, err.Error() + ". Nothing was saved"}
	}
	defer resp.Body.Close()
	var stacks []json.RawMessage
	if json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&stacks) != nil {
		return "", &failure{exitFailed, c.host + " gave an answer that is not Brine's. Nothing was saved"}
	}
	return resp.Header.Get(tokenHeader), nil
}

// save replaces the file in one step, readable by its user only.
func save(path, address, token string) error {
	data, err := json.Marshal(map[string]string{"url": address, "token": token})
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".cli-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }() // gone once it has its name
	err = errors.Join(f.Chmod(0o600), func() error { _, err := f.Write(append(data, '\n')); return err }(), f.Sync())
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func logout(_ context.Context, c *call) (int, error) {
	err := os.Remove(filepath.Join(c.Home, configFile))
	out := change{Action: c.verb, Outcome: "success"}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.Outcome = "up_to_date"
	case err != nil:
		return 0, &failure{exitFailed, fmt.Sprintf("~/%s could not be removed: %v", configFile, errors.Unwrap(err))}
	}
	c.print(out, func(w io.Writer) {
		if out.Outcome == "up_to_date" {
			fmt.Fprintf(w, "There is no saved login in ~/%s.\n", configFile)
		} else {
			fmt.Fprintln(w, "Logged out. The token still works; revoke it in Brine if it should not.")
		}
	})
	return exitDone, nil
}

func version(_ context.Context, c *call) (int, error) {
	c.print(map[string]string{"version": c.Version}, func(w io.Writer) { fmt.Fprintln(w, c.Version) })
	return exitDone, nil
}
