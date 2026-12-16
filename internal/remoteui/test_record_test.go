package remoteui

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/umayr/brine/internal/targetregistry"
)

// pairedRecord returns a synthetic HTTPS registry record. It names no real host.
func pairedRecord(t *testing.T) targetregistry.Record {
	t.Helper()
	return targetregistry.Record{ID: "server", Revision: 1, HTTPSAddress: "192.168.0.5:9443", HTTPSPairing: targetregistry.PairingSecret(fmt.Sprintf(
		`{"version":1,"certificateSha256":%q,"token":%q,"agentPublicKey":%q,"engineId":"11111111-1111-4111-8111-111111111111","generation":1,"engineKind":"docker","engineSocket":"unix:///run/docker.sock","daemonId":"synthetic"}`,
		strings.Repeat("11", 32), base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)), strings.Repeat("33", 32)))}
}

// deadlineRecorder models deadline-capable net/http responses in unit tests.
type deadlineRecorder struct{ *httptest.ResponseRecorder }

func (*deadlineRecorder) SetWriteDeadline(time.Time) error { return nil }
