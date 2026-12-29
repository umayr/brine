package web

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/distribution/reference"

	"github.com/umayr/brine/internal/engine"
	"github.com/umayr/brine/internal/fleet"
	"github.com/umayr/brine/internal/hostdeploy"
)

// objectPages are the engines' images, networks, volumes and disk use.
type objectPages struct {
	*Handler
	networkRange string // the file with the range for new networks
}

func (h *objectPages) routes(r router) {
	r.short.Get("/resources", h.resources)
	r.short.Get("/resources/images", h.imageList)
	r.short.Get("/resources/networks", h.networkPage)
	r.short.Get("/resources/volumes", h.volumePage)
	r.short.Get("/web/images", h.imageRows)
	r.long.Post("/web/images/pull", h.imagePull)
	r.long.Post("/web/hosts/{host}/images/pull", h.hostImagePull)
	r.long.Post("/web/hosts/{host}/images/{id}/remove", h.hostImageRemove)
	r.short.Get("/resources/disk", h.diskPage)
	// The engine's disk usage call is slow on a big engine.
	r.long.Get("/web/disk", h.diskUsage)
	r.long.Post("/web/disk/remove", h.diskRemove)
	r.short.Get("/web/networks/new", h.networkForm)
	// The host checks, then asks its engine.
	r.long.Post("/web/networks", h.networkCreate)
	r.long.Post("/web/networks/remove", h.networkRemove)
	r.short.Post("/settings/general/network-range", h.settingsNetworkRange)
}

func (h *objectPages) imageList(w http.ResponseWriter, r *http.Request) {
	data := &imageListData{
		pageData:            h.head(r, "resources/images"),
		RegistryCredentials: engine.Offers[engine.RegistryCredentialPuller](h.Agent.Engine()),
	}
	if h.fleetOn(r) {
		groups, ok := h.containers.groupsPage(w, r, kindImages)
		if !ok {
			return
		}
		data.Groups = groups
		data.PullHosts = h.pullHosts(r.Context(), r.URL.Query().Get("host"))
		// Of the hosts listed, those that can be changed.
		for _, host := range data.PullHosts {
			if host.Why == "" && slices.ContainsFunc(groups, func(g hostGroup) bool { return g.ID == host.ID }) {
				data.RemoveOn = append(data.RemoveOn, host)
			}
		}
	} else {
		data.RemoveOn = []pullHost{{ID: localGroupID}}
	}
	h.render(w, "images/index.html", data)
}

// --- HTMX partials ---

// imageRow is one image with the stacks or containers that use it.
type imageRow struct {
	engine.ImageInfo
	UsedBy []string
}

// Kept says what Dill tagged the image to keep it for, or "". Brine does not
// offer to remove a kept one.
func (r imageRow) Kept() string { return engine.KeptLabel(r.Tags) }

// ref is the name the row is called by: the first that is not of a copy Brine
// keeps, or "" for an image without one.
func (r imageRow) ref() string {
	for _, tag := range r.Tags {
		if engine.KeptLabel([]string{tag}) == "" {
			return tag
		}
	}
	return ""
}

// Repository and Tag are the parts of the shown name, which is short: a digest
// is cut, and a kept copy's own name is words. OtherTags are the further names,
// and FullName what the shown one leaves out.
func (r imageRow) Repository() string {
	ref := r.ref()
	switch {
	case len(r.Tags) == 0:
		return "untagged"
	case ref == "" && r.Kept() == "Kept for a snapshot":
		return "kept image" // it may be the one in use
	case ref == "":
		return "old image, kept"
	}
	name, _, _ := strings.Cut(ref, "@")
	return strings.TrimSuffix(name, ":"+imageTag(name))
}

func (r imageRow) Tag() string {
	if len(r.Tags) == 0 {
		return shortImage(r.ID)
	}
	ref := r.ref()
	if _, digest, ok := strings.Cut(ref, "@"); ok {
		tag := imageTag(ref)
		return tag + "@" + splitImageRef(digest).Head
	}
	return imageTag(ref)
}

func (r imageRow) OtherTags() []string {
	ref := r.ref()
	if ref == "" {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(r.Tags), func(tag string) bool { return tag == ref })
}

func (r imageRow) FullName() []string {
	switch ref := r.ref(); {
	case ref == "":
		return r.Tags
	case strings.Contains(ref, "@"):
		return []string{ref}
	}
	return nil
}

// Search is what the filter box matches.
func (r imageRow) Search() string {
	return strings.ToLower(strings.Join(slices.Concat([]string{r.ID, r.Kept()}, r.Tags, r.UsedBy), " "))
}

type imageRowsData struct {
	// Host is a paired host's ID, set only for the rows of that host.
	Host, HostName string
	Remote         bool
	// Why says why a change is off for the whole host, or "".
	Why    string
	Images []imageRow
	may
	// UsedByUnavailable is set when the containers, or the images some of them
	// use, could not be read. "Unused" would then be a guess, so an image with no
	// known user is shown as unavailable instead.
	UsedByUnavailable bool
	// Stale is set when the rows are of an earlier read.
	Stale bool
}

// Unused is whether the image is known to be used by nothing now.
func (d imageRowsData) Unused(r imageRow) bool {
	return !d.Stale && !d.UsedByUnavailable && len(r.UsedBy) == 0
}

// Group is the host in the rows' IDs.
func (d imageRowsData) Group() string { return cmp.Or(d.Host, localGroupID) }

// Removes is whether the page offers to remove the image: nothing uses it, as
// far as was read, and nothing keeps it.
func (d imageRowsData) Removes(r imageRow) bool {
	return d.CanOwn() && d.Why == "" && !d.UsedByUnavailable && len(r.UsedBy) == 0 && r.Kept() == ""
}

// Stays is why it does not, where the row does not already say it.
func (d imageRowsData) Stays(r imageRow) string {
	switch {
	case r.Kept() != "" || !d.CanOwn() || len(r.UsedBy) > 0:
		return r.Kept()
	case d.Why != "":
		return d.Why
	case d.UsedByUnavailable:
		return "Not offered while its use is not known."
	}
	return ""
}

// imageUsers names what uses each image. Managed containers name their stack;
// others name themselves. A container may name its image and not the ID; unsure is set when no image has that name, as any may be the one.
func imageUsers(images []engine.ImageInfo, containers []engine.ContainerInfo) (rows []imageRow, unsure bool) {
	rows = make([]imageRow, len(images))
	at := map[string]int{}
	for i, img := range images {
		rows[i].ImageInfo = img
		for _, name := range append([]string{img.ID, img.FullID}, img.Tags...) {
			if name != "" {
				at[fullName(name)] = i
			}
		}
	}
	for _, c := range containers {
		who := cmp.Or(c.Stack, c.Name)
		made := c.ImageID
		if _, found := at[fullName(made)]; !found {
			made = c.Image
		}
		for _, name := range append([]string{made}, c.ImageMounts...) {
			i, found := at[fullName(name)]
			if !found {
				unsure = unsure || c.ImageID == ""
			} else if !slices.Contains(rows[i].UsedBy, who) {
				rows[i].UsedBy = append(rows[i].UsedBy, who)
			}
		}
	}
	return rows, unsure
}

// fullName is one spelling for an image's names: docker.io/library/nginx for
// nginx:latest too, and an ID without its sha256.
func fullName(name string) string {
	name = strings.TrimPrefix(name, "sha256:")
	named, err := reference.ParseNormalizedNamed(name)
	if err != nil { // an ID
		return name
	}
	return reference.TagNameOnly(named).String()
}

func (h *objectPages) imageRows(w http.ResponseWriter, r *http.Request) {
	val, err := h.engines.Read(r.Context(), hostdeploy.LocalHost, kindImages)
	if err != nil {
		h.render(w, "image-list-error", err.Error())
		return
	}
	read := val.(fleet.ImagesRead)
	rows, unsure := imageUsers(read.Images, read.Containers)
	h.renderPacked(w, r, "image-rows", imageRowsData{may: mayOf(r), Images: rows, UsedByUnavailable: unsure || read.UsedByDown})
}

// imagePull sends one notice to the HTMX form after reading the engine response.
// The separate API endpoint retains its existing streaming response.
func (h *objectPages) imagePull(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	r.Body = http.MaxBytesReader(w, r.Body, 24*1024)
	if err := r.ParseForm(); err != nil {
		h.renderAlert(w, "error", "Invalid image pull form. Check the reference and try again.")
		return
	}
	ref := strings.TrimSpace(r.FormValue("ref"))
	if ref == "" {
		h.renderAlert(w, "error", "Image reference is required.")
		return
	}

	ctx := r.Context()
	pull := h.Agent.Engine().PullImage
	registry, username, password := r.PostForm.Get("registry"), r.PostForm.Get("registry_user"), r.PostForm.Get("registry_password")
	for _, field := range []string{"registry", "registry_user", "registry_password"} {
		if len(r.PostForm[field]) > 1 || r.URL.Query().Has(field) {
			h.renderAlert(w, "error", "Invalid registry credential fields.")
			return
		}
	}
	if registry != "" || username != "" || password != "" {
		if len(r.PostForm["ref"]) != 1 || r.URL.Query().Has("ref") || registry == "" || username == "" || password == "" {
			h.renderAlert(w, "error", "Enter one image reference, registry host, username and password or token.")
			return
		}
		if r.Header.Get("X-CSRF-Token") == "" {
			http.Error(w, "A CSRF header is required for registry credentials", http.StatusForbidden)
			return
		}
		live, release, ok := h.Auth.SessionContext(r)
		if !ok {
			http.Error(w, "Sign in to use registry credentials", http.StatusForbidden)
			return
		}
		defer release()
		ctx = live
		credentialPull, ok := h.Agent.Engine().(engine.RegistryCredentialPuller)
		if !ok {
			h.renderAlert(w, "error", "This engine does not support per-pull registry credentials.")
			return
		}
		pull = func(ctx context.Context, ref string) (io.ReadCloser, error) {
			return credentialPull.PullImageWithRegistryCredentials(ctx, ref, engine.RegistryPullCredentials{
				Registry: registry, Username: username, Password: password,
			})
		}
	}

	rc, err := pull(ctx, ref)
	if err != nil {
		if ctx.Err() != nil {
			h.renderAlert(w, "warning", imagePullUnconfirmed)
			return
		}
		if registry != "" {
			h.renderAlert(w, "error", "Credentialed pull unavailable. Use an explicit registry host matching the image reference, and check access and image inventory before retrying.")
			return
		}
		if why := pullReason(err.Error()); why != "" {
			h.renderAlert(w, "error", "The image was not pulled. "+why)
			return
		}
		h.renderAlert(w, "error", "Could not start reading image pull progress. Check the image reference and local engine; inspect image inventory before retrying.")
		return
	}
	defer rc.Close()

	reportedError, completeProgress := engine.ReadPullProgress(rc)
	switch {
	case reportedError != "" && registry == "" && pullReason(reportedError) != "":
		h.renderAlert(w, "error", "The image was not pulled. "+pullReason(reportedError))
	case reportedError != "":
		h.renderAlert(w, "error", "The engine reported an image pull error, such as a refused login or a missing image. Nothing was pulled. Check the image reference and local engine before retrying.")
	case completeProgress && ctx.Err() == nil:
		h.renderAlert(w, "info", "Engine finished reporting pull progress without an error. Refresh image inventory to verify the image.")
	default:
		h.renderAlert(w, "warning", imagePullUnconfirmed)
	}
}

const imagePullUnconfirmed = "Image pull could not be confirmed. Refresh image inventory and check the local engine before retrying."

type imageListData struct {
	pageData
	// RegistryCredentials is whether the engine can pull with them.
	RegistryCredentials bool
	// Groups is empty unless hosts are paired; the page is then the plain list.
	Groups []hostGroup
	// PullHosts is the Host select of the pull dialog, only when groups are on.
	PullHosts []pullHost
	// RemoveOn are the hosts whose unused images are offered for removal, in the
	// review that Disk usage has. Without paired hosts it is this one, unnamed.
	RemoveOn []pullHost
}

// pullHost is a host the pull dialog offers. A host that cannot pull is listed
// with the reason and is disabled.
type pullHost struct {
	ID, Name, Why string
	Selected      bool
}
