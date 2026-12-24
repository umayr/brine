package updates

// An update rule may wait some days before it takes a new version. Here is what
// that rests on: when each digest was first seen or says it was made, and which
// later versions were offered before the newest.

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/agentapi"
)

const (
	// MaxWaitDays is the longest wait, the default's and a rule's.
	MaxWaitDays = 30
	// seenKept is longer than any wait; maxSeen bounds what is kept at all.
	seenKept = 60 * 24 * time.Hour
	maxSeen  = 5000
	// maxPast bounds the versions remembered for each step of an image: one a
	// day through the longest wait.
	maxPast = MaxWaitDays + 1
)

// imagesBegan is before any image was made: a date before it, such as the 1970
// or 1980 of a reproducible build, says nothing.
var imagesBegan = time.Date(2013, 3, 1, 0, 0, 0, 0, time.UTC)

// sighting is what is known of the age of one digest of a repository.
type sighting struct {
	First time.Time `json:"first"`
	// Made is when the image says it was made; Asked is set once that was asked.
	Made  time.Time `json:"made,omitzero"`
	Asked bool      `json:"asked,omitempty"`
	Last  time.Time `json:"last"`
}

func repository(ref string) string {
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return ref
	}
	return named.Name()
}

// DefaultWait is the days a rule that has none of its own waits.
func (c *Checker) DefaultWait() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.st.WaitDays
}

var ErrWait = errors.New("the wait is between 0 and 30 days")

// SetDefaultWait keeps the days that rules without their own wait.
func (c *Checker) SetDefaultWait(days int) error {
	if days < 0 || days > MaxWaitDays {
		return ErrWait
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	c.st.WaitDays = days
	return c.save()
}

// Age is since when the digest of ref's repository counts as out: what the image
// says, when that can be so, and else when Brine first saw it. A digest not seen
// has none.
func (c *Checker) Age(ref, digest string) (since time.Time, published, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.st.Seen[repository(ref)+"@"+digest]
	if !ok {
		return time.Time{}, false, false
	}
	if s.Made.After(imagesBegan) && !s.Made.After(s.First) {
		return s.Made, true, true
	}
	return s.First, false, true
}

// see keeps that the digest is out, and what was answered of when it was made.
func (c *Checker) see(ref, digest string, first time.Time, asked bool, made int64) {
	if digest == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	key := repository(ref) + "@" + digest
	s, ok := c.st.Seen[key]
	if !ok {
		s.First = first
	}
	if asked {
		s.Asked = true
		if made != 0 {
			s.Made = time.Unix(made, 0).UTC()
		}
	}
	s.Last = c.now()
	if c.st.Seen == nil {
		c.st.Seen = map[string]sighting{}
	}
	c.st.Seen[key] = s
}

// dated are the digests of ref's repository whose date was asked for.
func (c *Checker) dated(ref string) (out []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	prefix := repository(ref) + "@"
	for key, s := range c.st.Seen {
		if digest, ok := strings.CutPrefix(key, prefix); ok && s.Asked {
			out = append(out, digest)
		}
	}
	return out
}

// pruneSeen drops what no check has seen for long; c.mu is held.
func (c *Checker) pruneSeen() (dropped bool) {
	before := len(c.st.Seen)
	maps.DeleteFunc(c.st.Seen, func(_ string, s sighting) bool { return c.now().Sub(s.Last) > seenKept })
	if over := len(c.st.Seen) - maxSeen; over > 0 {
		keys := slices.SortedFunc(maps.Keys(c.st.Seen), func(a, b string) int { return c.st.Seen[a].Last.Compare(c.st.Seen[b].Last) })
		for _, key := range keys[:over] {
			delete(c.st.Seen, key)
		}
	}
	return len(c.st.Seen) != before
}

// fallbacks are the remembered tags to ask about again: for each step the
// newest that will have waited days by the next listing.
func (c *Checker) fallbacks(ref string, past []Newer, days int) (tags []string) {
	if days == 0 {
		return nil
	}
	by := c.now().Add(versionsEvery)
	done := map[string]bool{}
	for _, n := range slices.Backward(past) {
		since, _, ok := c.Age(ref, n.Digest)
		if !done[n.Step] && ok && !since.AddDate(0, 0, days).After(by) {
			done[n.Step], tags = true, append(tags, n.Tag)
		}
	}
	return tags
}

// remember is the offers so far, oldest first, after a listing: asked tags that
// the registry did not answer for are gone from it.
func remember(past, newer, also []Newer, asked []string) []Newer {
	listed := append(slices.Clone(newer), also...)
	out := slices.DeleteFunc(slices.Clone(past), func(n Newer) bool {
		return slices.Contains(asked, n.Tag) && !slices.ContainsFunc(listed, func(l Newer) bool { return l.Tag == n.Tag })
	})
	for _, n := range listed {
		if at := slices.IndexFunc(out, func(o Newer) bool { return o.Tag == n.Tag }); at >= 0 {
			out[at].Digest = n.Digest
		} else if n.Step != "" {
			out = append(out, n)
		}
	}
	count := map[string]int{}
	for i := len(out) - 1; i >= 0; i-- {
		if count[out[i].Step]++; count[out[i].Step] > maxPast {
			out = slices.Delete(out, i, i+1)
		}
	}
	return out
}

// Still asks the registry whether the tag of ref still has the digest, for a
// service that runs the image imageID. Only a clear yes is one, and the error is
// that of a host that could not be asked.
func (c *Checker) Still(ctx context.Context, s Stack, service, ref, digest, imageID string) (bool, error) {
	d, err := c.source.Deploy(s)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, askTimeout)
	defer cancel()
	answer, err := c.source.Ask(ctx, d.Host, &agentapi.CheckImageUpdateRequest{Stack: s.Name, Service: service, Reference: ref, KnownDigest: digest, KnownImageId: imageID})
	return err == nil && answer.GetState() == agentapi.UpdateState_UPDATE_STATE_UNCHANGED, err
}
