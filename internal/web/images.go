package web

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/umayr/brine/internal/engine"
)

func (h *Handler) imageList(w http.ResponseWriter, r *http.Request) {
	data := &imageListData{
		pageData:            pageData{Page: "images"},
		RegistryCredentials: h.agent != nil && engine.Offers[engine.RegistryCredentialPuller](h.agent.Engine()),
	}
	if h.groupsOn(r) {
		groups, choices, ok := h.groupsPage(w, r, kindImages)
		if !ok {
			return
		}
		data.Groups, data.HostChoices = groups, choices
		data.PullHosts = h.pullHosts(r.Context(), r.URL.Query().Get("host"))
	}
	h.render(w, r, "images/index.html", data)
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

type imageRowsData struct {
	// Host is a paired host's ID, set only for the rows of that host.
	Host, HostName string
	Remote         bool
	// Why says why a change is off for the whole host, or "".
	Why    string
	Images []imageRow
	may
	// UsedByUnavailable is set when the container list could not be read. "Unused"
	// would then be a guess, so it is shown as unavailable instead.
	UsedByUnavailable bool
}

// imageUsers maps containers onto images by tag or ID. Managed containers name their
// stack; others name themselves.
func imageUsers(images []engine.ImageInfo, containers []engine.ContainerInfo) []imageRow {
	rows := make([]imageRow, len(images))
	for i, img := range images {
		rows[i].ImageInfo = img
		seen := map[string]bool{}
		for _, c := range containers {
			matched := c.Image == img.ID
			for _, tag := range img.Tags {
				matched = matched || c.Image == tag
			}
			if !matched {
				continue
			}
			who := c.Stack
			if who == "" {
				who = c.Name
			}
			if !seen[who] {
				seen[who] = true
				rows[i].UsedBy = append(rows[i].UsedBy, who)
			}
		}
	}
	return rows
}

func (h *Handler) imageRows(w http.ResponseWriter, r *http.Request) {
	images, err := h.agent.Engine().ListImages(r.Context())
	if err != nil {
		h.renderPartial(w, r, "image-list-error", err.Error())
		return
	}
	containers, containerErr := h.agent.Engine().ListContainers(r.Context())
	h.renderPartial(w, r, "image-rows", imageRowsData{may: mayOf(r), Images: imageUsers(images, containers), UsedByUnavailable: containerErr != nil})
}

// imagePull sends one notice to the HTMX form after reading the engine response.
// The separate API endpoint retains its existing streaming response.
func (h *Handler) imagePull(w http.ResponseWriter, r *http.Request) {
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
	pull := h.agent.Engine().PullImage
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
		live, release, ok := h.auth.SessionContext(r)
		if !ok {
			http.Error(w, "Sign in to use registry credentials", http.StatusForbidden)
			return
		}
		defer release()
		ctx = live
		credentialPull, ok := h.agent.Engine().(engine.RegistryCredentialPuller)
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

	reportedError, completeProgress := scanImagePullProgress(rc)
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

// Docker-compatible pulls report progress as newline-delimited JSON records.
// Unknown records make completion uncertain; later reported errors still count.
// Clean progress EOF is not evidence that the image is in local inventory.
func readImagePullProgress(r io.Reader) (reportedError, completeProgress bool) {
	said, completeProgress := scanImagePullProgress(r)
	return said != "", completeProgress
}

// scanImagePullProgress is [readImagePullProgress] with what the error said.
func scanImagePullProgress(r io.Reader) (reportedError string, completeProgress bool) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var seenProgress, unrecognized bool
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var record struct {
			Status      string
			Error       string
			ErrorDetail struct{ Message string }
		}
		if json.Unmarshal([]byte(line), &record) != nil {
			unrecognized = true
			continue
		}
		if record.Error != "" || record.ErrorDetail.Message != "" {
			return cmp.Or(record.ErrorDetail.Message, record.Error), false
		}
		if record.Status != "" {
			seenProgress = true
		} else {
			unrecognized = true
		}
	}
	return "", seenProgress && !unrecognized && scanner.Err() == nil
}
