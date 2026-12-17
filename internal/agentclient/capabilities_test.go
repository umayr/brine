package agentclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestCapabilitiesDocumentPreservesCredentialScopes(t *testing.T) {
	body := []byte(`{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities","inventory"],"deployment_grants":["stage"]}`)
	caps, e := parseCapabilities(body)
	if e != nil || strings.Join(caps, ",") != "monitor.session,monitor.capabilities,monitor.inventory,deployment.stage" {
		t.Fatal(caps, e)
	}
	for _, bad := range []string{`{}`, `{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities"],"deployment_grants":null}`, `{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities","session"],"deployment_grants":[]}`, `{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities"],"deployment_grants":["*"]}`} {
		if _, e = parseCapabilities([]byte(bad)); e == nil {
			t.Fatal("invalid capability document accepted")
		}
	}
}

// An agent with every grant, including secrets, lists more than 32 entries.
func TestCapabilitiesAcceptMoreThanThirtyTwoEntries(t *testing.T) {
	document := func(grants int) []byte {
		names := []string{`"secrets"`}
		for i := len(names); i < grants; i++ {
			names = append(names, fmt.Sprintf(`"grant-%d"`, i))
		}
		return []byte(`{"schema":"dill.agent.capabilities.v1","monitor":["session","capabilities"],"deployment_grants":[` + strings.Join(names, ",") + `]}`)
	}
	caps, err := parseCapabilities(document(31))
	if err != nil || len(caps) != 33 || !slices.Contains(caps, "deployment.secrets") {
		t.Fatal(len(caps), err)
	}
	if _, err := parseCapabilities(document(63)); err == nil {
		t.Fatal("accepted more than 64 entries")
	}
}
