package hosts

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"

	"github.com/umayr/brine/internal/agentapi"
)

// Brine and its agents are released together, and a release of Brine uses only
// an agent of that same release: neither carries code for an older or newer
// one. A development build has no release to compare and uses any agent.
//
// The one exception is Upgrade, with which Brine gives an agent of an earlier
// release its own. It is sent to a refused host, so it and what Describe says of
// it stay the same from release to release, as agent.proto says.

var releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

// IsRelease reports whether v names a release and not a development build.
func IsRelease(v string) bool { return releaseTag.MatchString(v) }

// refusedVersion says why the Brine running as brine does not use an agent that
// reports agent, in full and in a few words, or is empty.
func refusedVersion(brine, agent string) (why, note string) {
	if agent == brine || !IsRelease(brine) {
		return "", ""
	}
	agent = cmp.Or(agent, "(no version)")
	return fmt.Sprintf("Its agent runs Brine %s and this Brine is %s: both have to run the same version. It stays paired and its apps keep running. Upgrade the agent, and it is used again.", agent, brine),
		fmt.Sprintf("Agent %s, Brine %s", agent, brine)
}

// upgradeCommand replaces the agent that describes itself as d with one of this
// Brine's version, or is "" when its engine or the image is not known. The agent
// keeps its pairing in its folder, so the command holds no code.
func (m *Manager) upgradeCommand(d *agentapi.DescribeResponse) string {
	refusal := d.GetSelfUpgrade().GetRefusal()
	// Run beside a manager, or an agent without a container, the command would
	// make a second agent.
	if m.image == "" || refusal == agentapi.UpgradeCode_UPGRADE_CODE_MANAGED || refusal == agentapi.UpgradeCode_UPGRADE_CODE_NO_CONTAINER {
		return ""
	}
	selfUpgrade := d.SelfUpgrade != nil && refusal != agentapi.UpgradeCode_UPGRADE_CODE_OFF
	console := slices.Contains(d.GetFeatures(), agentapi.Feature_FEATURE_CONSOLE)
	command, err := joinCommand(d.GetEngine().GetKind(), d.GetAccess(), d.GetEngine().GetRootless(), console, selfUpgrade, m.image, "", true)
	if err != nil {
		return ""
	}
	return command + m.rangeFlag()
}
