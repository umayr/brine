package hosthelper

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestClientTransportFailures(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hhc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "s")
	req := Request{RunID: "run-00000001", RequestID: strings.Repeat("0", 32), Name: "x",
		Operation: Save, SnapshotID: "s1", Stack: "a", Service: "b"}
	ctx := context.Background()
	c := Client{socket}
	if out, err := c.Run(ctx, req); !errors.Is(err, ErrNotSent) || out.State != "" {
		t.Fatalf("no helper: %+v, %v", out, err)
	}

	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var answer atomic.Value
	var received atomic.Int32
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			if _, err := bufio.NewReader(conn).ReadString('\n'); err == nil {
				received.Add(1)
				conn.Write([]byte(answer.Load().(string)))
			}
			conn.Close()
		}
	}()
	answers := []string{
		"",
		"garbage\n",
		`{"state":"succeeded","run_id":"run-00000001"}`, // cut off
		`{"state":"succeeded","run_id":"run-99999999"}` + "\n",
		`{"state":"succeeded","run_id":"run-00000001","exit_code":1}` + "\n",
		`{"state":"stopped","run_id":"run-00000001","exit_code":1}` + "\n",
		`{"state":"failed","run_id":"run-00000001"}` + "\n",
		`{"state":"done","run_id":"run-00000001"}` + "\n",
		strings.Repeat("x", 2*maxMessage) + "\n",
	}
	for _, a := range answers {
		answer.Store(a)
		out, err := c.Run(ctx, req)
		if err != nil || out.State != Unknown {
			t.Errorf("%.40q: %+v, %v", a, out, err)
		}
		if err := c.Allowed(ctx, "x", "a", Save); err == nil {
			t.Errorf("%.40q: check passed", a)
		}
	}
	// One send per call: nothing is resent.
	if got, want := int(received.Load()), 2*len(answers); got != want {
		t.Errorf("sent %d requests, want %d", got, want)
	}
}
