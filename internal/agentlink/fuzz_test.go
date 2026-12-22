package agentlink

import (
	"bytes"
	"testing"

	"github.com/umayr/brine/internal/agentapi"
)

// The greeting is the one thing read from a connection that has proven nothing
// but holding some key.
func FuzzGreeting(f *testing.F) {
	var hello, reply bytes.Buffer
	_ = writeHello(&hello, &agentapi.AgentHello{JoinSecret: make([]byte, secretBytes)})
	_ = writeHello(&reply, &agentapi.BrineHello{Result: agentapi.BrineHello_RESULT_ACCEPTED})
	f.Add(hello.Bytes())
	f.Add(reply.Bytes())
	f.Add([]byte{0xff, 0xff, 0xff, 0xff})
	f.Add([]byte{0, 0, 0, 9, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		_ = readHello(r, &agentapi.AgentHello{})
		if read := len(data) - r.Len(); read > 4+maxHelloBytes {
			t.Fatalf("read %d bytes of a greeting", read)
		}
		_ = readHello(bytes.NewReader(data), &agentapi.BrineHello{})
	})
}

// A join code that is read can be written and read again.
func FuzzJoinCode(f *testing.F) {
	code, err := EncodeJoinCode(&agentapi.JoinCode{Url: "https://brine.example.com", BrineKey: make([]byte, 32), Secret: make([]byte, secretBytes), Access: agentapi.Access_ACCESS_DEPLOY})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(code)
	f.Add(codePrefix)
	f.Add(codePrefix + "CgFh")
	f.Fuzz(func(t *testing.T, text string) {
		code, err := DecodeJoinCode(text)
		if err != nil {
			return
		}
		again, err := EncodeJoinCode(code)
		if err != nil {
			t.Fatalf("read but not written: %v", err)
		}
		if _, err := DecodeJoinCode(again); err != nil {
			t.Fatal(err)
		}
	})
}
