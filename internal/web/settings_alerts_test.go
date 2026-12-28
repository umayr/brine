package web

import (
	"strings"
	"testing"

	"github.com/umayr/brine/internal/findings"
	"github.com/umayr/brine/internal/webhooks"
)

// A destination that cannot be read is said on the page and in Attention, and
// offers only removal.
func TestUnreadableAlertDestinationIsShown(t *testing.T) {
	t.Parallel()
	broken := webhooks.AlertDestination{ID: "row-3", Name: "Home", Broken: true, Error: "Cannot be read; delete it and add it again."}
	body := renderShellPage(t, "settings/alerts.html", &alertSettingsData{pageData: pageData{Page: "settings"}, On: true, Available: true, BrowserSession: true, Lost: true,
		Destinations: []alertView{{AlertDestination: broken}}})
	for _, want := range []string{broken.Error, `hx-post="/settings/alerts/row-3/delete"`, "An alert was lost", "Destination not readable"} {
		if !strings.Contains(body, want) {
			t.Error("missing", want)
		}
	}
	if strings.Contains(body, "/settings/alerts/row-3/test") {
		t.Error("an unreadable destination offers a test")
	}
	items := buildAttention(attentionInput{Facts: findings.Facts{Destinations: []webhooks.AlertDestination{broken}, AlertsLost: true}})
	if len(items) != 2 || items[0].Sev != attentionUnknown || items[1].Sev != attentionUnknown {
		t.Fatalf("%+v", items)
	}
}
