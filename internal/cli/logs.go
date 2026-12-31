package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// logs prints the containers one after the other, or side by side with --follow.
func logs(ctx context.Context, c *call) (int, error) {
	all, err := c.containers(ctx)
	if err != nil {
		return 0, reading(err)
	}
	var names []string
	for _, x := range all {
		if len(c.args) == 0 || x.Service == c.args[0] {
			names = append(names, strings.TrimPrefix(x.Name, "/"))
		}
	}
	switch {
	case len(names) == 0 && len(c.args) > 0:
		return 0, &failure{exitRefused, fmt.Sprintf("%s has no container of the service %q", c.stack, c.args[0])}
	case len(names) == 0:
		return 0, &failure{exitRefused, c.stack + " has no containers"}
	}
	var mu sync.Mutex
	write := func(name, line string) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case c.json:
			if data, err := encode(map[string]string{"container": name, "line": line}, ""); err == nil {
				_, _ = c.Out.Write(data)
			}
		case len(names) > 1:
			fmt.Fprintf(c.Out, "%s | %s\n", safe(name), safe(line))
		default:
			fmt.Fprintln(c.Out, safe(line))
		}
	}
	errs := make([]error, len(names))
	if !c.follow {
		for i, name := range names {
			errs[i] = c.stream(ctx, name, write)
		}
	} else {
		var wg sync.WaitGroup
		for i, name := range names {
			wg.Go(func() { errs[i] = c.stream(ctx, name, write) })
		}
		wg.Wait()
		if ctx.Err() != nil { // stopped by the person
			return exitDone, nil
		}
	}
	return exitDone, reading(errors.Join(errs...))
}

// stream prints one container's log, which the API sends as events.
func (c *call) stream(ctx context.Context, name string, write func(name, line string)) error {
	q := url.Values{"tail": {fmt.Sprint(c.tail)}, "follow": {fmt.Sprint(c.follow)}}
	resp, err := c.do(ctx, http.MethodGet, c.path("/containers/"+url.PathEscape(name)+"/logs?"+q.Encode()), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	in := bufio.NewScanner(resp.Body)
	in.Buffer(nil, 1<<20)
	for done := false; in.Scan(); {
		line, isData := strings.CutPrefix(in.Text(), "data: ")
		switch {
		case in.Text() == "event: done":
			done = true
		case isData && done && line == "stream ended":
			return nil
		case isData && done:
			return errors.New(line)
		case isData:
			write(name, line)
		}
	}
	return &linkError{sent: true, text: "the log of " + name + " ended early"}
}
