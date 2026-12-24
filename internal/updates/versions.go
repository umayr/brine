package updates

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/agentapi"
	"github.com/umayr/brine/internal/imagetags"
)

// Later versions of a tag are looked for once a day for each host and image,
// whichever stacks use it. A listing is many requests where a digest check is
// one, so the answer is shared and kept.
const (
	versionsEvery = 24 * time.Hour
	// versionsKept is how long an answer no stack asks for again stays.
	versionsKept = 7 * 24 * time.Hour
)

// Version is what is known of later versions of an image's tag.
type Version struct {
	// State is Available, Current or CannotTell.
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
	// Source is the running image's org.opencontainers.image.source label, as
	// the image says it: not to be trusted as an address. What Brine shows
	// holds the link to the release notes made from it.
	Source string  `json:"release_notes,omitempty"`
	Newer  []Newer `json:"newer,omitempty"`
	// Also are versions offered before the newest that are still listed, and
	// Past all offers remembered; see wait.go.
	Also    []Newer   `json:"also,omitempty"`
	Past    []Newer   `json:"past,omitempty"`
	Checked time.Time `json:"checked_at,omitzero"`
	Due     time.Time `json:"due,omitzero"`
}

// Newer is a later version: Step is patch, minor or major.
type Newer struct {
	Step   string `json:"step"`
	Tag    string `json:"tag"`
	Digest string `json:"digest,omitempty"`
}

// Tagged is the "repository:tag" and the tag of a reference. There is none for
// a digest without a tag.
func Tagged(ref string) (image, tag string, ok bool) {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", "", false
	}
	if _, digested := named.(reference.Digested); digested {
		if _, has := named.(reference.Tagged); !has {
			return "", "", false
		}
	}
	t, ok := reference.TagNameOnly(named).(reference.Tagged)
	if !ok {
		return "", "", false
	}
	return named.Name() + ":" + t.Tag(), t.Tag(), true
}

// attach is what a service is shown with: nothing for a tag that is no version,
// such as latest, which the digest check covers. c.mu is held.
func (c *Checker) attach(host string, image Image) *Version {
	key, tag, ok := Tagged(image.Reference)
	if !ok || image.Never {
		return nil
	}
	switch err := imagetags.Parse(tag); {
	case errors.Is(err, imagetags.ErrNotVersion):
		return nil
	case err != nil:
		return &Version{State: CannotTell, Reason: err.Error()}
	}
	v, ok := c.st.Versions[host+" "+key]
	if !ok {
		return &Version{State: CannotTell, Reason: "not checked yet"}
	}
	v.Newer, v.Also, v.Past = slices.Clone(v.Newer), slices.Clone(v.Also), nil
	v.Due = time.Time{}
	return &v
}

// forgetVersions drops what is saved of a registry's images; c.mu is held.
func (c *Checker) forgetVersions(named string) {
	maps.DeleteFunc(c.st.Versions, func(key string, _ Version) bool {
		_, image, _ := strings.Cut(key, " ")
		return registry(image) == named
	})
}

// versions looks for later versions of one service's tag when the saved answer
// is old. It reports false when the host's agent cannot. refused are the check's
// registries that refused the saved login, which is not tried again.
func (c *Checker) versions(ctx context.Context, s Stack, host string, image Image, wait int, asked bool, turned int, refused map[string]bool) bool {
	key, tag, ok := Tagged(image.Reference)
	if !ok || image.Never || imagetags.Parse(tag) != nil {
		return true
	}
	key = s.Host + " " + key
	failures := host + " " + registry(image.Reference)
	if refused[failures] {
		return true
	}
	now := c.now()
	c.mu.Lock()
	old, have := c.st.Versions[key]
	logins := c.logins
	held := now.Before(c.failed[failures].until) || now.Before(c.failed["tags "+failures].until)
	c.mu.Unlock()
	if !asked && (held || have && now.Before(old.Due)) {
		return true
	}
	ask, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	request := &agentapi.CheckImageVersionsRequest{Stack: s.Name, Service: image.Service, Reference: image.Reference, AlsoTags: c.fallbacks(image.Reference, old.Past, wait)}
	if wait > 0 {
		request.WantMade, request.Dated = true, c.dated(image.Reference)
	}
	answer, err := c.source.AskVersions(ask, host, request)
	if errors.Is(err, ErrUnsupported) {
		return false
	}
	// A host that did not answer says nothing of the registry.
	if err != nil {
		return true
	}
	v := Version{Source: answer.GetSource(), Checked: now, Due: now.Add(versionsEvery), Past: old.Past}
	seen := func(n *agentapi.NewerTag) Newer {
		c.see(image.Reference, n.GetDigest(), now, n.GetMadeAsked(), n.GetMade())
		return Newer{Step: n.GetStep(), Tag: n.GetTag(), Digest: n.GetDigest()}
	}
	switch answer.GetState() {
	case agentapi.UpdateState_UPDATE_STATE_NOT_RUNNING:
		return true
	case agentapi.UpdateState_UPDATE_STATE_CURRENT:
		v.State = Current
	case agentapi.UpdateState_UPDATE_STATE_AVAILABLE:
		v.State = Available
		for _, n := range answer.GetNewer() {
			v.Newer = append(v.Newer, seen(n))
		}
		for _, n := range answer.GetAlso() {
			also := seen(n)
			if at := slices.IndexFunc(old.Past, func(p Newer) bool { return p.Tag == also.Tag }); at >= 0 {
				also.Step = old.Past[at].Step
				v.Also = append(v.Also, also)
			}
		}
	default:
		v.State, v.Reason = CannotTell, reasonText(answer.GetReason(), answer.GetNotSent())
	}
	if v.State != CannotTell {
		v.Past = remember(old.Past, v.Newer, v.Also, request.AlsoTags)
	}
	// The login changed while this was asked.
	if !c.noteRegistry("tags "+failures, answer.GetReason(), logins) {
		return true
	}
	refused[failures] = answer.GetReason() == loginRefused
	c.mu.Lock()
	defer c.mu.Unlock()
	if until := c.failed["tags "+failures].until; now.Before(until) {
		// What was found before stays; only the next try moves.
		if have && old.State != CannotTell && answer.GetReason() != loginRefused {
			v = old
		}
		v.Due = until
	}
	if c.turned == turned {
		if c.st.Versions == nil {
			c.st.Versions = map[string]Version{}
		}
		c.st.Versions[key] = v
	}
	return true
}
