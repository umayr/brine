package plan

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/docker/go-units"
	"github.com/umayr/brine/dill/internal/config"
	"github.com/umayr/brine/dill/internal/orchestrator"
)

// comparison is a service as the recipe asks for it, beside its container.
type comparison struct {
	stack        string
	svc          *config.Service
	live         *orchestrator.LiveConfig
	localImageID string
	secrets      []config.ResolvedSecret

	wantHash, gotHash string
	// edited says that the recipe changed since the container was created. What
	// only the container has was then taken out of the recipe. Otherwise an
	// engine or an image added it.
	edited bool
	// brokered and hadFiles say how the container got its secrets, and fileMode
	// that it is now to get them as target files.
	brokered, hadFiles, fileMode bool

	diffs []FieldDiff
}

func (c *comparison) add(field, before, after string) {
	c.diffs = append(c.diffs, FieldDiff{Field: field, Before: before, After: after})
}

// diffConfigsChecked compares a service with its container, field by field.
func diffConfigsChecked(name string, svc *config.Service, live *orchestrator.LiveConfig, localImageID, stackName, target string, secrets []config.ResolvedSecret) ([]FieldDiff, error) {
	if live.CapSets != nil {
		restated := *live
		restated.CapAdd, restated.CapDrop = podmanCapDiff(svc, live.CapSets)
		live = &restated
	}
	wantHash, err := config.SecretServiceConfigHash(stackName, name, svc, target, secrets)
	if err != nil {
		return nil, fmt.Errorf("hashing desired config: %w", err)
	}
	gotHash := live.SystemLabels["dill.config-hash"]
	_, brokered := live.SystemLabels[orchestrator.SecretEnabledLabel]
	_, hadFiles := live.SystemLabels[orchestrator.SecretFilesLabel]
	c := &comparison{
		stack: stackName, svc: svc, live: live, localImageID: localImageID, secrets: secrets,
		wantHash: wantHash, gotHash: gotHash, edited: gotHash != "" && gotHash != wantHash,
		brokered: brokered, hadFiles: hadFiles, fileMode: target == config.SecretFileTarget,
	}
	c.compareDefinition()
	c.compareImage()
	c.compareEnvironment()
	c.diffs = append(c.diffs, variableDiffs(live.SecretVariables, secretVariables(svc))...)
	if err := c.comparePorts(); err != nil {
		return nil, err
	}
	if err := c.compareMounts(); err != nil {
		return nil, err
	}
	c.compareNetworkMode()
	c.diffs = append(c.diffs, diffNetworks(name, svc, live, stackName, gotHash != wantHash)...)
	c.compareValues()
	if err := c.compareResources(); err != nil {
		return nil, err
	}
	c.diffs = append(c.diffs, diffProcessFields(svc, live)...)
	c.diffs = append(c.diffs, diffRuntimeFields(svc, live, gotHash == wantHash)...)
	c.compareLabels()
	if len(c.diffs) == 0 && c.definitionChanged() {
		// Only a hash over secret file content is left unsaid by compareDefinition.
		c.add("secret_files", "previous", "changed")
	}
	// Sort diffs for deterministic output.
	sort.Slice(c.diffs, func(i, j int) bool { return c.diffs[i].Field < c.diffs[j].Field })
	return c.diffs, nil
}

// definitionChanged reports a hash that differs. A container without one counts
// only if its service has secrets.
func (c *comparison) definitionChanged() bool {
	return (c.gotHash != "" || len(c.svc.Secrets) > 0) && c.gotHash != c.wantHash
}

// takenOut are the names that the container has, the recipe no longer sets and
// the image does not set to the same value.
func (c *comparison) takenOut(has, wanted, inherited map[string]string) []string {
	if !c.edited {
		return nil
	}
	var names []string
	for k, got := range has {
		_, isWanted := wanted[k]
		image, exists := inherited[k]
		if !isWanted && !(exists && image == got) {
			names = append(names, k)
		}
	}
	return names
}

func (c *comparison) compareDefinition() {
	if !c.definitionChanged() {
		return
	}
	if c.hadFiles || c.fileMode && len(c.svc.Secrets) > 0 {
		return // a hash over secret file content is never rendered
	}
	if len(c.svc.Secrets) == 0 {
		c.add("config_hash", c.gotHash, c.wantHash)
		return
	}
	c.add("secret_references", "previous", "changed")
	for _, r := range c.secrets {
		c.add("secret."+r.Name, "previous", r.Revision)
	}
}

func (c *comparison) compareImage() {
	svc, live := c.svc, c.live
	want, got := normalizeImageID(c.localImageID), normalizeImageID(live.ImageID)
	// Guarded creates use a metadata-checked immutable ID, but the desired
	// hash deliberately retains the original image reference. Accept that
	// representation only with matching desired provenance, an actual pinned
	// live content ID, and known desired content. Reference/config changes
	// must not be hidden merely because two tags resolve to the same image.
	pinnedReference := c.gotHash != "" && c.gotHash == c.wantHash &&
		immutableImageID(live.Image) && immutableImageID(got) && immutableImageID(want) &&
		normalizeImageID(live.Image) == got
	// Podman reports the name it resolved a reference to, alpine:3.21 perhaps as
	// docker.io/library/alpine:3.21. Where the hash shows the reference to be as
	// written, the two local IDs alone say whether its content still runs.
	resolvedName := live.NameResolved && c.gotHash != "" && c.gotHash == c.wantHash &&
		immutableImageID(got) && immutableImageID(want)
	// Only the content of a pinned image matters: a container may have been
	// created from the reference or from an ID, and the hash covers the reference.
	if svc.PinnedImage == "" && svc.Image != live.Image && !pinnedReference && !resolvedName {
		c.add("image", live.Image, svc.Image)
		return
	}
	// Same tag, different local image: the registry tag moved or the image was
	// rebuilt locally. Recreate so the container picks it up.
	if want != got && (svc.PinnedImage != "" || want != "" && got != "") {
		c.add("image_id", shortImageID(got), shortImageID(want))
	}
}

// secretVariables is the secret of each variable that a service's grants name.
func secretVariables(svc *config.Service) map[string]string {
	out := map[string]string{}
	for _, g := range svc.Secrets {
		if g.Variable != "" {
			out[g.Variable] = g.Name
		}
	}
	return out
}

// variableDiffs names the variables that are set from another secret, or no longer.
func variableDiffs(has, wanted map[string]string) []FieldDiff {
	describe := func(secret string) string {
		if secret == "" {
			return ""
		}
		return "secret " + secret
	}
	var out []FieldDiff
	for _, k := range slices.Sorted(maps.Keys(has)) {
		if wanted[k] == "" {
			out = append(out, FieldDiff{Field: "variable." + k, Before: describe(has[k])})
		}
	}
	for _, k := range slices.Sorted(maps.Keys(wanted)) {
		if has[k] != wanted[k] {
			out = append(out, FieldDiff{Field: "variable." + k, Before: describe(has[k]), After: describe(wanted[k])})
		}
	}
	return out
}

// compareEnvironment never renders a value: only names and the kind of change.
func (c *comparison) compareEnvironment() {
	for k, want := range c.svc.Environment {
		got, exists := c.live.Env[k]
		if exists && want == got {
			continue
		}
		before := RedactValue(got)
		if !exists {
			before = "[unset]"
		}
		c.add("env."+k, before, RedactValue(want))
	}
	for _, k := range c.takenOut(c.live.Env, c.svc.Environment, c.live.ImageEnv) {
		after := "[unset]"
		if inherited, exists := c.live.ImageEnv[k]; exists {
			after = cmp.Or(RedactValue(inherited), "[empty]")
		}
		c.add("env."+k, cmp.Or(RedactValue(c.live.Env[k]), "[empty]"), after)
	}
}

func (c *comparison) compareLabels() {
	for k, want := range c.svc.Labels {
		if got, exists := c.live.UserLabels[k]; !exists || want != got {
			c.add("label."+k, got, want)
		}
	}
	for _, k := range c.takenOut(c.live.UserLabels, c.svc.Labels, c.live.ImageLabels) {
		c.add("label."+k, cmp.Or(c.live.UserLabels[k], "[empty]"), c.live.ImageLabels[k])
	}
}

func (c *comparison) comparePorts() error {
	desired, err := config.NormalizePorts(c.svc.Ports)
	if err != nil {
		return fmt.Errorf("normalizing ports: %w", err)
	}
	c.diffs = append(c.diffs, diffPorts(desired, c.live.Ports)...)
	return nil
}

func (c *comparison) compareMounts() error {
	desired, err := c.svc.NormalizedVolumes()
	if err != nil {
		return fmt.Errorf("normalizing volumes: %w", err)
	}
	desired = config.ResolveVolumes(desired, c.stack)
	if !c.live.RelabelKnown {
		for i := range desired {
			desired[i].Relabel = ""
		}
	}
	if len(c.svc.Secrets) == 0 && !c.brokered && !c.hadFiles {
		c.diffs = append(c.diffs, c.diffOrdinaryMounts(desired, c.live.Volumes)...)
		return nil
	}

	if !c.live.MountsKnown || (c.live.UserNSMode != "" && c.live.UserNSMode != "host") || len(c.live.UIDMap) > 0 || len(c.live.GIDMap) > 0 {
		return config.ErrSecretUnavailable
	}
	ordinary, changed := secretMountDrift(c.secrets, desired, withoutImageParents(c.live))
	labelled := c.live.SystemLabels[orchestrator.SecretEnabledLabel] == "true"
	if c.fileMode {
		labelled = c.hadFiles && !c.brokered
	}
	if changed || len(c.svc.Secrets) == 0 || !labelled {
		c.add("secret_mounts", "previous", "checked configuration")
	}
	// A stale/moved secret bind can occupy an ordinary target. Never render
	// any live mount source inventory from a secret-marked service.
	for _, d := range c.diffOrdinaryMounts(desired, ordinary) {
		if d.Before != "" {
			d.Before = "previous mount"
		}
		if d.After != "" {
			d.After = "configured mount"
		}
		c.diffs = append(c.diffs, d)
	}
	return nil
}

// diffOrdinaryMounts compares the mounts that hold no secret.
func (c *comparison) diffOrdinaryMounts(desired, mounted []config.VolumeMount) []FieldDiff {
	// What the engine added by itself is not drift. A recipe that asks for a
	// propagation is still compared with what the container has.
	mounted = slices.Clone(mounted)
	for i, v := range mounted {
		if c.live.AddedPropagation[v.Target] && slices.ContainsFunc(desired, func(d config.VolumeMount) bool {
			return d.Target == v.Target && d.Propagation == ""
		}) {
			mounted[i].Propagation = ""
		}
	}
	// Tmpfs mounts are compared separately from their inspected options. Podman
	// does not list them among the mounts at all.
	diffs := diffVolumes(withoutTmpfs(desired), withoutTmpfs(mounted))
	diffs = append(diffs, diffTmpfs(desired, c.live)...)
	if c.edited {
		diffs = append(diffs, removedMounts(desired, mounted, c.live)...)
	}
	return diffs
}

// compareNetworkMode treats "", "bridge" and "default" as equivalent: Docker
// reports "bridge" for a container on a user-defined network even when the
// recipe names no mode.
func (c *comparison) compareNetworkMode() {
	svc, live := c.svc, c.live
	switch {
	case svc.NetworkOwner != "":
		if svc.NamespaceID == "" || live.NetworkMode != "container:"+svc.NamespaceID {
			c.add("network", live.NetworkMode, "service "+svc.NetworkOwner)
		}
	case len(svc.Networks) > 0:
		// The primary network is reported as the mode; see diffNetworks.
	case normalizeNetworkMode(svc.NetworkMode) != normalizeNetworkMode(live.NetworkMode):
		c.add("network", live.NetworkMode, svc.NetworkMode)
	}
}

// compareValues compares the fields that are one value each.
func (c *comparison) compareValues() {
	svc, live := c.svc, c.live

	// The engine gives a container whose recipe names no user the image's.
	user := svc.User
	if user == "" && live.User != "" {
		user = live.ImageUser
	}
	// A check the container inherited from its image is not drift.
	health, gotHealth := "", strings.Join(live.HealthTest, " ")
	healthDiffers := len(live.HealthTest) > 0 && !slices.Equal(live.HealthTest, live.ImageHealthTest)
	if svc.HealthCheck != nil {
		test, err := config.NormalizeHealthCheckTest(svc.HealthCheck.Test)
		health = strings.Join(test, " ")
		healthDiffers = err == nil && health != gotHealth
	}
	command, gotCommand := strings.Join(svc.Command, " "), strings.Join(live.Command, " ")
	wantInit := svc.Init != nil && *svc.Init
	cpuset, err := config.CanonicalCpuset(live.Cpuset)
	if err != nil {
		cpuset = live.Cpuset
	}

	for _, f := range []struct {
		differs              bool
		field, before, after string
	}{
		{normalizeRestart(svc.Restart) != normalizeRestart(live.RestartPolicy) || svc.RetryLimit() != live.RestartRetries,
			"restart", restartDisplay(live.RestartPolicy, live.RestartRetries), restartDisplay(svc.Restart, svc.RetryLimit())},
		{user != live.User, "user", live.User, user},
		{healthDiffers, "health_test", gotHealth, health},
		// An empty entrypoint or command means the image's.
		{len(svc.Entrypoint) > 0 && !slices.Equal(svc.Entrypoint, live.Entrypoint),
			"entrypoint", fmt.Sprintf("%q", live.Entrypoint), fmt.Sprintf("%q", svc.Entrypoint)},
		{len(svc.Command) > 0 && command != gotCommand, "command", gotCommand, command},
		{!stringSetsEqual(svc.CapAdd, live.CapAdd),
			"capAdd", strings.Join(sortedStrings(live.CapAdd), ","), strings.Join(sortedStrings(svc.CapAdd), ",")},
		{svc.Privileged != live.Privileged, "privileged", strconv.FormatBool(live.Privileged), strconv.FormatBool(svc.Privileged)},
		{wantInit != live.Init, "init", strconv.FormatBool(live.Init), strconv.FormatBool(wantInit)},
		{string(svc.Cpuset) != cpuset, "cpuset", live.Cpuset, string(svc.Cpuset)},
	} {
		if f.differs {
			c.add(f.field, f.before, f.after)
		}
	}
}

// compareResources compares only the limits that are asked for, and those an
// edited recipe no longer asks for. The rest are the engine's own defaults,
// notably Podman's limit on processes.
func (c *comparison) compareResources() error {
	want, err := config.NormalizeResources(c.svc)
	if err != nil {
		return fmt.Errorf("normalizing resources: %w", err)
	}
	got := c.live.Resources
	for _, f := range []struct {
		name      string
		want, got int64
	}{
		{"memLimit", want.Memory, got.Memory},
		{"memReservation", want.MemoryReservation, got.MemoryReservation},
		{"cpus", want.NanoCPUs, got.NanoCPUs},
		{"cpuShares", want.CPUShares, got.CPUShares},
		{"pidsLimit", want.PidsLimit, got.PidsLimit},
	} {
		if f.want == 0 {
			// Podman sets a process limit of its own.
			if c.edited && f.got > 0 && f.name != "pidsLimit" {
				c.add(f.name, formatResourceValue(f.name, f.got), "")
			}
			continue
		}
		// Engines represent unlimited PIDs as either zero or -1.
		if f.name == "pidsLimit" && f.want == -1 && f.got <= 0 {
			continue
		}
		if f.want != f.got {
			c.add(f.name, formatResourceValue(f.name, f.got), formatResourceValue(f.name, f.want))
		}
	}
	return nil
}

// diffNetworks reports which networks (and aliases) a service gains or loses.
// Services without declared attachments keep the implicit stack network; they
// only get a network diff when their definition changed and the live container
// is attached somewhere else, which explains a removed attachment.
func diffNetworks(name string, svc *config.Service, live *orchestrator.LiveConfig, stack string, hashChanged bool) []FieldDiff {
	if !live.NetworksKnown || svc.NetworkOwner != "" || svc.NetworkMode != "" {
		return nil
	}
	resolved, err := svc.ResolveNetworks(stack, name)
	if err != nil {
		return nil
	}
	want := map[string]string{}
	fixed := map[string]config.ResolvedNetwork{}
	if len(resolved) == 0 {
		if !hashChanged {
			return nil
		}
		want[stack] = formatAttachment(nil)
	}
	for _, r := range resolved {
		want[r.EngineName] = formatAttachment(r.ExplicitAliases(name)) + formatAddresses(r.IPv4Address, r.IPv6Address, r.MACAddress)
		fixed[r.EngineName] = r
	}
	// The service name is an implicit alias everywhere except on declared external networks.
	external := map[string]bool{}
	explicit := map[string][]string{}
	for _, r := range resolved {
		external[r.EngineName] = r.External
		explicit[r.EngineName] = r.ExplicitAliases(name)
	}
	liveMap := map[string]string{}
	for _, a := range live.Attachments {
		var aliases []string
		for _, alias := range a.Aliases {
			// What the recipe asks for counts, also when an engine adds it by itself:
			// a container's name and ID, and in Docker its hostname.
			if !slices.Contains(explicit[a.Network], alias) &&
				(alias == live.ID || (len(live.ID) >= 12 && alias == live.ID[:12]) || alias == live.InspectedName ||
					(alias == name && !external[a.Network]) || (svc.Hostname != "" && alias == svc.Hostname)) {
				continue
			}
			aliases = append(aliases, alias)
		}
		// Only what the recipe fixes is compared. An engine can leave it out, as
		// for a stopped container: then an unchanged recipe is taken as applied.
		r := fixed[a.Network]
		same := func(want, have string) string {
			if want == "" || have == "" && !hashChanged {
				return want
			}
			return have
		}
		liveMap[a.Network] = formatAttachment(aliases) +
			formatAddresses(same(r.IPv4Address, a.IPv4Address), same(r.IPv6Address, a.IPv6Address), same(r.MACAddress, strings.ToLower(a.MACAddress)))
	}
	if len(live.Attachments) == 0 {
		for _, n := range live.Networks {
			liveMap[n] = formatAttachment(nil)
			if len(resolved) == 0 {
				continue
			}
			// Aliases are unknown for adapters that only report names.
			if w, ok := want[n]; ok {
				liveMap[n] = w
			}
		}
	}
	var diffs []FieldDiff
	for n, w := range want {
		if g, ok := liveMap[n]; !ok {
			diffs = append(diffs, FieldDiff{Field: "network." + n, Before: "", After: w})
		} else if g != w {
			diffs = append(diffs, FieldDiff{Field: "network." + n, Before: g, After: w})
		}
	}
	for n, g := range liveMap {
		if _, ok := want[n]; !ok {
			diffs = append(diffs, FieldDiff{Field: "network." + n, Before: g, After: ""})
		}
	}
	return diffs
}

func formatAttachment(aliases []string) string {
	if len(aliases) == 0 {
		return "attached"
	}
	a := slices.Clone(aliases)
	sort.Strings(a)
	return "attached aliases=" + strings.Join(a, ",")
}

// Memory values are reported in bytes; CPUs use the same core units as Pkl.
func formatResourceValue(field string, value int64) string {
	if field == "cpus" {
		return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%09d", value/1_000_000_000, value%1_000_000_000), "0"), ".")
	}
	return strconv.FormatInt(value, 10)
}

// RedactValue is what Dill renders in place of an environment value.
func RedactValue(v string) string {
	if v == "" {
		return ""
	}
	return "[redacted]"
}

// restartDisplay renders a policy and its retry limit the way engines spell it.
func restartDisplay(policy string, retries int) string {
	if retries == 0 {
		return policy
	}
	return fmt.Sprintf("%s:%d", policy, retries)
}

func normalizeRestart(r string) string {
	if r == "" || r == "no" {
		return "no"
	}
	return r
}

// formatAddresses is the fixed addresses of an attachment as a plan shows them.
func formatAddresses(ipv4, ipv6, mac string) string {
	var out strings.Builder
	for _, f := range [][2]string{{"ipv4Address", ipv4}, {"ipv6Address", ipv6}, {"macAddress", mac}} {
		if f[1] != "" {
			out.WriteString(" " + f[0] + "=" + f[1])
		}
	}
	return out.String()
}

// normalizeNetworkMode treats Docker's default bridge mode representations as
// equivalent to an unset network mode in the desired config.
func normalizeNetworkMode(m string) string {
	if m == "" || m == "bridge" || m == "default" {
		return ""
	}
	return m
}

// normalizeImageID strips the algorithm prefix so Docker and Podman IDs compare.
func normalizeImageID(id string) string {
	return strings.TrimPrefix(id, "sha256:")
}

// immutableImageID distinguishes a full engine content ID from a tag, short
// prefix or missing evidence. Both adapters use SHA-256 content identities.
func immutableImageID(id string) bool {
	id = normalizeImageID(id)
	if len(id) != 64 {
		return false
	}
	for _, c := range id {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// shortImageID returns the first 12 hex characters of an image ID for display.
func shortImageID(id string) string {
	id = normalizeImageID(id)
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// diffVolumes returns FieldDiff entries for the desired mounts that differ. For
// those only the container has, see removedMounts.
func diffVolumes(desired, live []config.VolumeMount) []FieldDiff {
	key := func(v config.VolumeMount) string { return v.Target }

	desiredSet := make(map[string]config.VolumeMount, len(desired))
	for _, v := range desired {
		desiredSet[key(v)] = v
	}
	liveSet := make(map[string]config.VolumeMount, len(live))
	for _, v := range live {
		liveSet[key(v)] = v
	}

	var diffs []FieldDiff
	for k, dv := range desiredSet {
		lv, exists := liveSet[k]
		if !exists {
			diffs = append(diffs, FieldDiff{Field: "volume." + k, Before: "", After: volStr(dv)})
		} else if volStr(dv) != volStr(lv) {
			diffs = append(diffs, FieldDiff{Field: "volume." + k, Before: volStr(lv), After: volStr(dv)})
		}
	}
	return diffs
}

// removedMounts returns the mounts of the container that an edited recipe no
// longer asks for. An anonymous volume is not one: the new container keeps it.
func removedMounts(desired, live []config.VolumeMount, c *orchestrator.LiveConfig) []FieldDiff {
	wanted := func(target string) bool {
		return slices.ContainsFunc(desired, func(d config.VolumeMount) bool { return d.Target == target })
	}
	var diffs []FieldDiff
	for _, v := range withoutTmpfs(live) {
		if !wanted(v.Target) && !slices.ContainsFunc(c.AnonymousVolumes, func(a config.VolumeMount) bool { return a.Target == v.Target }) {
			diffs = append(diffs, FieldDiff{Field: "volume." + v.Target, Before: volStr(v)})
		}
	}
	for _, t := range c.Tmpfs {
		if !wanted(t.Target) {
			diffs = append(diffs, FieldDiff{Field: "tmpfs." + t.Target, Before: describeTmpfs(t.Options)})
		}
	}
	return diffs
}

func volStr(v config.VolumeMount) string {
	// Include Type so that changing a named volume to a bind mount (or vice
	// versa) is detected even when source and target strings are the same.
	t := v.Type
	if t == "" {
		t = "volume"
	}
	s := t + ":" + v.Source + ":" + v.Target
	if v.ReadOnly {
		s += ":ro"
	}
	// The engine default (rprivate, which an engine may also report as empty)
	// is not written, so an unset propagation never reads as drift.
	if p := v.EffectivePropagation(); p != "" && p != config.DefaultBindPropagation {
		s += ":" + p
	}
	if v.Relabel != "" {
		s += ":relabel " + v.Relabel
	}
	return s
}

// stringSetsEqual reports whether a and b contain the same strings (order-independent).
func stringSetsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]int, len(a))
	for _, s := range a {
		set[s]++
	}
	for _, s := range b {
		set[s]--
		if set[s] < 0 {
			return false
		}
	}
	return true
}

// sortedStrings returns a sorted copy of ss.
func sortedStrings(ss []string) []string {
	out := make([]string, len(ss))
	copy(out, ss)
	sort.Strings(out)
	return out
}

// withoutImageParents is the live mounts without the anonymous volumes the image
// declares on a folder that holds secret files, such as VOLUME /run. The files
// are mounted over them, so they neither hide nor expose one.
func withoutImageParents(live *orchestrator.LiveConfig) []config.VolumeMount {
	return slices.DeleteFunc(slices.Clone(live.Volumes), func(m config.VolumeMount) bool {
		return strings.HasPrefix("/run/secrets/", strings.TrimSuffix(m.Target, "/")+"/") &&
			slices.ContainsFunc(live.AnonymousVolumes, func(a config.VolumeMount) bool { return a.Target == m.Target }) &&
			slices.ContainsFunc(live.ImageVolumes, func(v string) bool { return path.Clean(v) == m.Target })
	})
}

// Secret paths never flow into ordinary volume rendering, including drifted,
// writable, missing and extra mounts. Unknown mount metadata fails upstream.
func secretMountDrift(desired []config.ResolvedSecret, configured, live []config.VolumeMount) ([]config.VolumeMount, bool) {
	want := map[string]config.ResolvedSecret{}
	sources := map[string]bool{}
	for _, s := range desired {
		want[s.Target] = s
		sources[s.HostPath] = true
	}
	ordinaryTargets := map[string]bool{}
	for _, m := range configured {
		ordinaryTargets[m.Target] = true
	}
	ordinary := []config.VolumeMount{}
	seen := map[string]bool{}
	changed := false
	for _, m := range live {
		overlaps := false
		for t := range want {
			if m.Target == "/" || t == m.Target || strings.HasPrefix(t, m.Target+"/") || strings.HasPrefix(m.Target, t+"/") {
				overlaps = true
			}
		}
		// A mount the recipe asks for beside the secrets is an ordinary one also
		// under /run/secrets: it is compared, source and all, like any other.
		underSecrets := (strings.HasPrefix(m.Target, "/run/secrets/") || m.Target == "/run/secrets") && !ordinaryTargets[m.Target]
		if underSecrets || sources[m.Source] || overlaps {
			s, ok := want[m.Target]
			if !ok || seen[m.Target] || m.Type != "bind" || m.Source != s.HostPath || !m.ReadOnly {
				changed = true
			}
			seen[m.Target] = true
		} else {
			// Unknown host-file binds are not image-injected anonymous volumes.
			changed = changed || m.Type == "bind" && !ordinaryTargets[m.Target]
			ordinary = append(ordinary, m)
		}
	}
	for t := range want {
		if !seen[t] {
			changed = true
		}
	}
	return ordinary, changed
}

func withoutTmpfs(vols []config.VolumeMount) []config.VolumeMount {
	out := make([]config.VolumeMount, 0, len(vols))
	for _, v := range vols {
		if v.Type != "tmpfs" {
			out = append(out, v)
		}
	}
	return out
}

func describeTmpfs(o config.TmpfsOptions) string { return strings.Join(o.EngineOptions(), ",") }

// diffTmpfs compares each desired tmpfs mount with the inspected one. The
// exec, suid and dev flags are always compared; size and mode only when set,
// because an engine reports its own values otherwise.
func diffTmpfs(desired []config.VolumeMount, live *orchestrator.LiveConfig) []FieldDiff {
	if !live.HostConfigKnown {
		return nil
	}
	liveByTarget := map[string]config.TmpfsOptions{}
	for _, t := range live.Tmpfs {
		liveByTarget[t.Target] = t.Options
	}
	var diffs []FieldDiff
	for _, v := range desired {
		if v.Type != "tmpfs" {
			continue
		}
		want := config.TmpfsOptions{NoExec: true, NoSuid: true, NoDev: true}
		if v.Tmpfs != nil {
			want = *v.Tmpfs
		}
		got, ok := liveByTarget[v.Target]
		field := "tmpfs." + v.Target
		if !ok {
			diffs = append(diffs, FieldDiff{Field: field, Before: "", After: describeTmpfs(want)})
			continue
		}
		differs := want.NoExec != got.NoExec || want.NoSuid != got.NoSuid || want.NoDev != got.NoDev ||
			(want.Size != 0 && want.Size != got.Size) ||
			(want.Mode != nil && (got.Mode == nil || *want.Mode != *got.Mode))
		if differs {
			diffs = append(diffs, FieldDiff{Field: field, Before: describeTmpfs(got), After: describeTmpfs(want)})
		}
	}
	return diffs
}

// diffProcessFields compares readOnlyRootFilesystem, groupAdd, platform,
// workingDir, extraHosts and logging. The first three of those that engines
// report exactly as configured are compared even when unset; the others only
// when set, since an engine or image fills in its own defaults. Removing a
// previously configured value is detected by config_hash.
func diffProcessFields(svc *config.Service, live *orchestrator.LiveConfig) []FieldDiff {
	var diffs []FieldDiff
	if svc.ReadOnlyRootFilesystem != live.ReadOnlyRootFS {
		diffs = append(diffs, FieldDiff{Field: "readOnlyRootFilesystem", Before: fmt.Sprint(live.ReadOnlyRootFS), After: fmt.Sprint(svc.ReadOnlyRootFilesystem)})
	}
	if want := svc.NormalizedGroups(); !stringSetsEqual(want, live.GroupAdd) {
		diffs = append(diffs, FieldDiff{Field: "groupAdd", Before: strings.Join(sortedStrings(live.GroupAdd), ","), After: strings.Join(want, ",")})
	}
	// Docker reports the dropped capabilities as given; Podman's are restated by
	// podmanCapDiff. CapDropKnown is false where neither is possible, leaving
	// config_hash. The security option and PID mode are reported as given.
	if want := svc.NormalizedCapDrop(); live.CapDropKnown && !slices.Equal(want, live.CapDrop) {
		diffs = append(diffs, FieldDiff{Field: "capDrop", Before: strings.Join(live.CapDrop, ","), After: strings.Join(want, ",")})
	}
	if svc.NoNewPrivileges != live.NoNewPrivileges {
		diffs = append(diffs, FieldDiff{Field: "noNewPrivileges", Before: fmt.Sprint(live.NoNewPrivileges), After: fmt.Sprint(svc.NoNewPrivileges)})
	}
	if live.DevicesKnown {
		var want []string
		for _, d := range svc.Devices {
			want = append(want, d.String())
		}
		if !stringSetsEqual(want, live.Devices) {
			diffs = append(diffs, FieldDiff{Field: "devices", Before: strings.Join(sortedStrings(live.Devices), ","), After: strings.Join(sortedStrings(want), ",")})
		}
		gpus := ""
		if svc.GPUs != nil {
			gpus = svc.GPUs.String()
		}
		if gpus != live.GPUs {
			diffs = append(diffs, FieldDiff{Field: "gpus", Before: live.GPUs, After: gpus})
		}
	}
	if (svc.PidMode == "host") != (live.PIDMode == "host") {
		diffs = append(diffs, FieldDiff{Field: "pidMode", Before: pidModeText(live.PIDMode), After: pidModeText(svc.PidMode)})
	}
	// Engines report the container ID prefix when no hostname was set, so the
	// hostname is compared only when declared.
	if want := svc.NormalizedHostname(); want != "" && !strings.EqualFold(want, live.Hostname) {
		diffs = append(diffs, FieldDiff{Field: "hostname", Before: live.Hostname, After: want})
	}
	var wantHosts, gotHosts []string
	for _, h := range svc.NormalizedExtraHosts() {
		wantHosts = append(wantHosts, h.Entry())
	}
	for _, e := range live.ExtraHosts {
		if h, ok := config.ParseExtraHostEntry(e); ok {
			gotHosts = append(gotHosts, h.Entry())
		} else {
			gotHosts = append(gotHosts, e)
		}
	}
	if !slices.Equal(wantHosts, gotHosts) {
		diffs = append(diffs, FieldDiff{Field: "extraHosts", Before: strings.Join(gotHosts, ","), After: strings.Join(wantHosts, ",")})
	}
	if svc.Platform != "" && live.Platform != "" && !platformMatchesLive(svc.Platform, live.Platform) {
		diffs = append(diffs, FieldDiff{Field: "platform", Before: live.Platform, After: svc.Platform})
	}
	if svc.WorkingDir != "" && svc.WorkingDir != live.WorkingDir {
		diffs = append(diffs, FieldDiff{Field: "workingDir", Before: live.WorkingDir, After: svc.WorkingDir})
	}
	if svc.Logging != nil {
		if before, after, differs := diffLogging(*svc.Logging, live); differs {
			diffs = append(diffs, FieldDiff{Field: "logging", Before: before, After: after})
		}
	}
	return diffs
}

// pidModeText renders a PID mode, naming the engine default.
func pidModeText(mode string) string {
	if mode == "host" {
		return "host"
	}
	return "private"
}

// platformMatchesLive compares the desired platform with an inspected one. A
// live platform without a variant (Podman reports none) matches any variant.
func platformMatchesLive(want, got string) bool {
	wo, wa, wv := config.SplitPlatform(want)
	parts := strings.Split(got, "/")
	if len(parts) < 2 || parts[0] != wo || parts[1] != wa {
		return false
	}
	return len(parts) < 3 || wv == "" || parts[2] == wv
}

func describeLogging(l config.Logging) string {
	l = l.Normalized()
	out := l.Driver
	if l.MaxSize != nil {
		out += " max-size=" + strconv.FormatInt(*l.MaxSize, 10)
	}
	if l.MaxFile != nil {
		out += " max-file=" + strconv.Itoa(*l.MaxFile)
	}
	if l.Compress != nil {
		out += " compress=" + strconv.FormatBool(*l.Compress)
	}
	return out
}

// diffLogging compares the driver and the options the desired logging sets.
// Docker reports max-size as the string it was given, Podman as a rounded
// human-readable size of the byte count.
func diffLogging(want config.Logging, live *orchestrator.LiveConfig) (before, after string, differs bool) {
	want = want.Normalized()
	after = describeLogging(want)
	if live.LogDriver == "" {
		return "unknown", after, true
	}
	got := config.Logging{Driver: live.LogDriver}
	// Podman's json-file is its k8s-file driver under another name.
	if got.Driver == "k8s-file" {
		got.Driver = "json-file"
	}
	differs = got.Driver != want.Driver
	if want.MaxSize != nil {
		if live.LogSizeText != "" {
			differs = differs || live.LogSizeText != units.HumanSize(float64(*want.MaxSize))
		} else if size, err := units.FromHumanSize(live.LogOptions["max-size"]); err == nil && size > 0 {
			got.MaxSize = &size
			differs = differs || size != *want.MaxSize
		} else {
			differs = true
		}
	}
	if want.MaxFile != nil {
		n, err := strconv.Atoi(live.LogOptions["max-file"])
		if err == nil {
			got.MaxFile = &n
		}
		differs = differs || err != nil || n != *want.MaxFile
	}
	if want.Compress != nil {
		compress := live.LogOptions["compress"] == "true"
		got.Compress = &compress
		differs = differs || !compress
	}
	if live.LogSizeText != "" {
		return got.Driver + " max-size=" + live.LogSizeText, after, differs
	}
	return describeLogging(got), after, differs
}
