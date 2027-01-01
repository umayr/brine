//go:build linux || darwin

package server

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/umayr/brine/internal/agentlink"
	"github.com/umayr/brine/internal/auth"
	"github.com/umayr/brine/internal/config"
	"github.com/umayr/brine/internal/switches"
	"github.com/umayr/brine/internal/testutil"
)

// The lowest role that reaches each route. Every route must be listed: a new
// route without an entry fails TestEveryRouteIsClassified.
//
//   - public: no sign-in.
//   - viewer, deployer, owner: that role or a higher one, by browser session
//     with a CSRF token on a change, or by API token. The old API token is an
//     owner's.
//   - metrics: the owner, and the metrics key.
//   - git: a token that may be a deployer's, as the password of HTTP Basic, and
//     nothing else: no session.
//   - token-owner: the API token, or a token of the role owner, as a push
//     takes: no session.
//   - propose: a token that proposes changes, and nobody else, the owner
//     included. Such a token reaches no other route.
//
// The decisions are made in auth.Middleware, before any handler, from the one
// table in internal/auth/roles.go; a route that table leaves out is the owner's.
// Some routes also refuse an API token in their handler (credentials, backups,
// secret bindings, pairing, console, host deploy writes,
// webhook changes), and some fields of a deployer's route are the owner's
// (roles_acts_test.go).
var routeClasses = map[string]string{
	"GET /git/{host}/{name}.git/info/refs":        "git",
	"POST /git/{host}/{name}.git/git-upload-pack": "git",
	// An owner's token alone; the GET that begins a push is the fetch's.
	"POST /git/{host}/{name}.git/git-receive-pack": "git-push",

	"POST /api/stacks/{host}/{name}/diff": "token-owner",

	"GET /api/stacks/{host}/{name}/waiting": "viewer",
	"GET /routines":                         "viewer",
	"GET /routines/{id}":                    "viewer",
	"GET /web/routines/{id}":                "viewer",

	"GET /stacks/{host}/{name}/move":               "viewer",
	"GET /web/stacks/{host}/{name}/move":           "viewer",
	"GET /api/stacks/{host}/{name}/move":           "viewer",
	"POST /web/attention/hidden":                   "deployer",
	"POST /web/stacks/{host}/{name}/move/review":   "owner",
	"POST /web/stacks/{host}/{name}/move/start":    "owner",
	"POST /web/stacks/{host}/{name}/move/cancel":   "owner",
	"POST /web/stacks/{host}/{name}/move/continue": "owner",
	"POST /web/stacks/{host}/{name}/move/return":   "owner",
	"POST /web/stacks/{host}/{name}/move/unmark":   "owner",

	"GET /settings/groups":                             "owner",
	"POST /settings/groups":                            "owner",
	"POST /settings/groups/{id}":                       "owner",
	"POST /settings/groups/{id}/stacks":                "owner",
	"POST /settings/groups/{id}/move":                  "owner",
	"POST /settings/groups/{id}/rule":                  "owner",
	"POST /settings/groups/{id}/delete":                "owner",
	"GET /api/groups":                                  "viewer",
	"POST /api/groups":                                 "owner",
	"PUT /api/groups/{id}":                             "owner",
	"DELETE /api/stacks/{host}/{name}/waiting":         "deployer",
	"DELETE /api/groups/{id}":                          "owner",
	"POST /web/stacks/{host}/{name}/update-rule/group": "owner",
	"PUT /api/stacks/{host}/{name}/update-rule/group":  "owner",

	"GET /api/routines":                           "viewer",
	"GET /api/routines/{id}":                      "viewer",
	"GET /api/hosts/{host}":                       "viewer",
	"GET /web/hosts/{host}/maintenance":           "viewer",
	"GET /web/hosts/{host}/stop-all":              "deployer",
	"POST /web/hosts/{host}/stop-all":             "deployer",
	"POST /web/hosts/{host}/bring-back":           "deployer",
	"POST /web/hosts/{host}/maintenance/stop":     "deployer",
	"POST /web/hosts/{host}/maintenance/dismiss":  "deployer",
	"POST /api/hosts/{host}/stop-all":             "deployer",
	"POST /api/hosts/{host}/bring-back":           "deployer",
	"POST /api/routines":                          "owner",
	"PUT /api/routines/{id}":                      "owner",
	"DELETE /api/routines/{id}":                   "owner",
	"POST /api/routines/{id}/plan":                "deployer",
	"POST /api/routines/{id}/start":               "deployer",
	"POST /api/routines/{id}/runs/{run}/continue": "deployer",
	"POST /api/routines/{id}/runs/{run}/stop":     "deployer",
	"POST /api/routines/{id}/runs/{run}/answer":   "deployer",
	"POST /api/routines/{id}/webhook":             "owner",
	"DELETE /api/routines/{id}/webhook":           "owner",

	"GET /web/routines/{id}/runs/{run}/items/{n}": "deployer",
	"POST /web/routines":                          "owner",
	"POST /web/routines/{id}":                     "owner",
	"POST /web/routines/{id}/delete":              "owner",
	"POST /web/routines/{id}/plan":                "deployer",
	"POST /web/routines/{id}/start":               "deployer",
	"POST /web/routines/{id}/continue":            "deployer",
	"POST /web/routines/{id}/stop":                "deployer",
	"POST /web/routines/{id}/answer":              "deployer",
	"POST /web/routines/{id}/webhook":             "owner",
	"POST /web/routines/{id}/webhook/delete":      "owner",

	"GET /settings/tokens":                         "owner",
	"GET /settings/people":                         "owner",
	"POST /settings/tokens":                        "owner",
	"POST /settings/tokens/revoke":                 "owner",
	"GET /login":                                   "public",
	"POST /login":                                  "public",
	"GET /login/factor":                            "public",
	"POST /login/factor":                           "public",
	"GET /settings/second-factor":                  "owner",
	"POST /settings/second-factor":                 "owner",
	"GET /api/health":                              "public",
	"POST /logout":                                 "viewer",
	"GET /metrics":                                 "metrics",
	"GET /settings/agents":                         "owner",
	"POST /settings/agents":                        "owner",
	"GET /drafts/{id}":                             "owner",
	"POST /drafts/{id}/review":                     "owner",
	"POST /drafts/{id}/accept":                     "owner",
	"POST /drafts/{id}/discard":                    "owner",
	"GET /settings/files":                          "owner",
	"POST /settings/files":                         "owner",
	"POST /settings/switches/{name}":               "owner",
	"POST /web/stacks/{host}/{name}/data":          "owner",
	"POST /web/stacks/{host}/{name}/data/view":     "owner",
	"POST /web/stacks/{host}/{name}/data/download": "owner",
	"POST /settings/tokens/days":                   "owner",

	"POST /mcp":                                "propose",
	"GET /mcp":                                 "propose",
	"DELETE /mcp":                              "propose",
	"GET /api/agent/attention":                 "propose",
	"GET /api/agent/stacks":                    "propose",
	"GET /api/attention":                       "viewer",
	"GET /api/agent/stacks/{host}/{name}":      "propose",
	"GET /api/agent/stacks/{host}/{name}/logs": "propose",
	"POST /api/agent/check":                    "propose",
	"GET /api/agent/drafts":                    "propose",
	"POST /api/agent/drafts":                   "propose",
	"GET /api/agent/drafts/{id}":               "propose",
	"PUT /api/agent/drafts/{id}":               "propose",
	"DELETE /api/agent/drafts/{id}":            "propose",
	"POST /api/agent/drafts/{id}/plan":         "propose",

	"GET /api/stacks/":                         "viewer",
	"GET /api/recipes/":                        "owner",
	"GET /api/stacks/{host}/{name}/containers": "viewer",
	"POST /api/stacks/{host}/{name}/start":     "deployer",
	"POST /api/stacks/{host}/{name}/stop":      "deployer",
	"POST /api/stacks/{host}/{name}/restart":   "deployer",

	"DELETE /api/images/{id}":                            "owner",
	"POST /api/images/remove-unused":                     "owner",
	"POST /web/disk/remove":                              "owner",
	"GET /web/networks/new":                              "deployer",
	"POST /web/networks":                                 "deployer",
	"POST /web/networks/remove":                          "owner",
	"POST /settings/general/network-range":               "owner",
	"GET /api/disk-usage":                                "viewer",
	"GET /resources/disk":                                "viewer",
	"GET /web/disk":                                      "viewer",
	"DELETE /api/recipes/{slug}/":                        "owner",
	"DELETE /api/stacks/{host}/{name}/":                  "owner",
	"DELETE /api/stacks/{host}/{name}/files/{filename}/": "owner",
	"DELETE /api/webhooks/endpoints/{id}":                "owner",
	"DELETE /api/webhooks/triggers/{id}":                 "owner",
	"DELETE /web/recipes/{slug}":                         "owner",
	"DELETE /web/stacks/{host}/{name}/files/{filename}":  "owner",
	"GET /":                                                      "viewer",
	"GET /activity":                                              "viewer",
	"GET /api/backup":                                            "owner",
	"GET /api/containers/":                                       "viewer",
	"GET /api/containers/{id}/":                                  "viewer",
	"GET /api/containers/{id}/logs":                              "viewer",
	"GET /api/images/":                                           "viewer",
	"GET /api/recipes/{slug}/":                                   "owner",
	"GET /api/stacks/{host}/{name}/":                             "deployer",
	"GET /api/stacks/{host}/{name}/files":                        "deployer",
	"GET /api/stacks/{host}/{name}/versions":                     "deployer",
	"GET /api/stacks/{host}/{name}/versions/{number}":            "deployer",
	"GET /api/stacks/{host}/{name}/files/{filename}/":            "deployer",
	"GET /api/stacks/{host}/{name}/git":                          "deployer",
	"GET /api/stacks/{host}/{name}/plan":                         "deployer",
	"GET /api/stacks/{host}/{name}/validate":                     "deployer",
	"GET /api/webhooks/":                                         "owner",
	"GET /api/webhooks/deliveries/{id}/attempts":                 "owner",
	"GET /api/webhooks/requests":                                 "owner",
	"GET /attention":                                             "viewer",
	"GET /containers":                                            "viewer",
	"GET /containers/{id}":                                       "viewer",
	"GET /hosts":                                                 "viewer",
	"GET /hosts/{id}":                                            "viewer",
	"GET /hosts/{id}/containers/{cid}":                           "viewer",
	"GET /resources/images":                                      "viewer",
	"GET /resources/networks":                                    "viewer",
	"GET /resources/volumes":                                     "viewer",
	"GET /web/recipe-stacks/{id}":                                "owner",
	"GET /recipes":                                               "owner",
	"GET /recipes/new":                                           "owner",
	"GET /recipes/{slug}/edit":                                   "owner",
	"GET /resources":                                             "viewer",
	"GET /settings":                                              "viewer",
	"GET /api/alerts":                                            "owner",
	"GET /settings/alerts":                                       "owner",
	"GET /settings/reliability":                                  "owner",
	"POST /settings/reliability":                                 "owner",
	"POST /settings/foundations":                                 "owner",
	"POST /settings/foundations/move":                            "owner",
	"GET /api/foundations":                                       "viewer",
	"PUT /api/foundations":                                       "owner",
	"POST /settings/limits":                                      "owner",
	"POST /settings/time-zone":                                   "owner",
	"GET /settings/alerts/fields":                                "owner",
	"POST /settings/alerts":                                      "owner",
	"POST /settings/alerts/{id}":                                 "owner",
	"POST /settings/alerts/{id}/delete":                          "owner",
	"POST /settings/alerts/{id}/test":                            "owner",
	"GET /settings/audit":                                        "owner",
	"GET /settings/audit/export":                                 "owner",
	"GET /settings/export":                                       "owner",
	"GET /settings/backup":                                       "owner",
	"POST /settings/backup/destinations":                         "owner",
	"POST /settings/backup/destinations/delete":                  "owner",
	"GET /settings/general":                                      "owner",
	"GET /settings/git":                                          "owner",
	"POST /settings/git":                                         "owner",
	"POST /settings/git/defaults":                                "owner",
	"POST /settings/git/fingerprint":                             "owner",
	"POST /settings/git/delete":                                  "owner",
	"GET /settings/registries":                                   "owner",
	"POST /settings/registries":                                  "owner",
	"POST /settings/registries/delete":                           "owner",
	"POST /settings/registries/test":                             "owner",
	"GET /settings/live-updates":                                 "viewer",
	"GET /settings/metrics-history":                              "owner",
	"GET /settings/metrics-history/clear":                        "owner",
	"GET /api/metrics-history/clear":                             "owner",
	"GET /settings/secrets":                                      "owner",
	"POST /settings/secrets":                                     "owner",
	"POST /settings/secrets/remove":                              "owner",
	"GET /settings/webhooks":                                     "owner",
	"GET /stacks":                                                "viewer",
	"GET /routines/new":                                          "owner",
	"GET /routines/{id}/edit":                                    "owner",
	"GET /stacks/new":                                            "owner",
	"GET /stacks/{host}/{name}":                                  "viewer",
	"GET /stacks/{host}/{name}/edit":                             "owner",
	"GET /stacks/{host}/{name}/variables":                        "owner",
	"GET /variables":                                             "owner",
	"GET /web/attention/count":                                   "viewer",
	"GET /web/containers":                                        "viewer",
	"GET /web/containers/{id}/console":                           "owner",
	"GET /web/containers/{id}/logs":                              "viewer",
	"GET /web/stacks/{host}/{name}/logs":                         "viewer",
	"POST /web/stacks/{host}/{name}/logs/save":                   "viewer",
	"GET /settings/logs":                                         "viewer",
	"GET /web/containers/{id}/metrics":                           "viewer",
	"GET /web/dashboard":                                         "viewer",
	"GET /web/usage":                                             "viewer",
	"GET /web/stacks/{host}/{name}/usage":                        "viewer",
	"GET /web/stacks/{host}/{name}/used-by":                      "deployer",
	"GET /web/attention/hidden":                                  "viewer",
	"GET /web/attention/hosts":                                   "viewer",
	"GET /web/host-groups/{host}":                                "viewer",
	"GET /web/hosts/stream":                                      "viewer",
	"GET /web/hosts/{host}/containers/{id}/console":              "owner",
	"GET /web/hosts/{host}/containers/{id}/logs":                 "viewer",
	"GET /web/hosts/{host}/containers/{id}/metrics":              "viewer",
	"GET /web/hosts/{host}/history":                              "viewer",
	"GET /web/hosts/{host}/summary":                              "viewer",
	"GET /web/hosts/{host}/usage":                                "viewer",
	"GET /web/images":                                            "viewer",
	"GET /web/palette":                                           "viewer",
	"GET /web/stacks":                                            "viewer",
	"GET /web/stacks/{host}/{name}/containers":                   "viewer",
	"GET /web/stacks/{host}/{name}/jobs":                         "deployer",
	"GET /web/stacks/{host}/{name}/line-counts":                  "deployer",
	"GET /web/stacks/{host}/{name}/volumes":                      "viewer",
	"GET /web/stacks/{host}/{name}/drift":                        "viewer",
	"GET /web/stacks/{host}/{name}/host/history":                 "viewer",
	"GET /web/stacks/{host}/{name}/host/kept":                    "viewer",
	"GET /web/stacks/{host}/{name}/host/snapshots":               "viewer",
	"GET /web/stacks/{host}/{name}/host/output":                  "viewer",
	"GET /web/stacks/{host}/{name}/host/status":                  "viewer",
	"GET /web/stacks/{host}/{name}/host/waits":                   "viewer",
	"GET /api/stacks/{host}/{name}/updates":                      "viewer",
	"GET /web/stacks/{host}/{name}/managed-secrets":              "owner",
	"GET /web/stacks/{host}/{name}/needed-secrets":               "owner",
	"GET /web/stacks/{host}/{name}/variables":                    "owner",
	"PATCH /api/recipes/{slug}/":                                 "owner",
	"PATCH /api/stacks/{host}/{name}/git":                        "owner",
	"POST /web/stacks/{host}/{name}/approval/on":                 "owner",
	"POST /web/stacks/{host}/{name}/approval/off":                "owner",
	"GET /web/stacks/{host}/{name}/host/review":                  "deployer",
	"GET /web/stacks/{host}/{name}/versions/{number}":            "deployer",
	"GET /stacks/{host}/{name}/restore":                          "owner",
	"POST /web/stacks/{host}/{name}/auto-rollback":               "owner",
	"PUT /api/stacks/{host}/{name}/auto-rollback":                "owner",
	"POST /api/backup":                                           "owner",
	"POST /api/containers/{id}/restart":                          "deployer",
	"POST /api/containers/{id}/start":                            "deployer",
	"POST /api/containers/{id}/stop":                             "deployer",
	"GET /web/catalog/{source}/{app}":                            "owner",
	"POST /web/catalog/{source}/{app}":                           "owner",
	"GET /settings/catalogs":                                     "owner",
	"GET /stacks/{host}/{name}/recipe":                           "owner",
	"POST /stacks/{host}/{name}/recipe":                          "owner",
	"POST /stacks/{host}/{name}/recipe/accept":                   "owner",
	"POST /stacks/{host}/{name}/recipe/skip":                     "owner",
	"GET /api/stacks/{host}/{name}/recipe":                       "owner",
	"POST /settings/catalogs":                                    "owner",
	"POST /settings/catalogs/{id}/refresh":                       "owner",
	"POST /settings/catalogs/{id}/remove":                        "owner",
	"GET /api/catalog":                                           "owner",
	"POST /api/catalog/stacks":                                   "owner",
	"POST /api/compose":                                          "owner",
	"POST /web/compose":                                          "owner",
	"POST /web/compose/stacks":                                   "owner",
	"POST /web/compose/running":                                  "owner",
	"POST /web/compose/running/stacks":                           "owner",
	"POST /api/images/pull":                                      "owner",
	"POST /api/recipes/":                                         "owner",
	"POST /api/stacks/":                                          "owner",
	"GET /repositories":                                          "owner",
	"GET /repositories/{id}":                                     "owner",
	"GET /api/repositories":                                      "owner",
	"GET /api/repositories/{id}":                                 "owner",
	"GET /api/repositories/{id}/switch":                          "owner",
	"POST /api/repositories":                                     "owner",
	"DELETE /api/repositories/{id}":                              "owner",
	"POST /api/repositories/{id}/sync":                           "owner",
	"POST /api/repositories/{id}/stacks":                         "owner",
	"POST /api/repositories/{id}/switch":                         "owner",
	"POST /api/repositories/{id}/place/review":                   "owner",
	"POST /api/repositories/{id}/place":                          "owner",
	"POST /web/repositories/{id}/place/review":                   "owner",
	"POST /web/repositories/{id}/place":                          "owner",
	"POST /web/repositories":                                     "owner",
	"POST /web/repositories/{id}/remove":                         "owner",
	"POST /web/repositories/{id}/sync":                           "owner",
	"POST /web/repositories/{id}/stacks":                         "owner",
	"POST /web/repositories/{id}/switch":                         "owner",
	"POST /web/repositories/{id}/switch/apply":                   "owner",
	"POST /web/repositories/{id}/changes":                        "owner",
	"PUT /api/repositories/{id}/changes":                         "owner",
	"POST /api/stacks/git":                                       "owner",
	"POST /api/stacks/{host}/{name}/down":                        "deployer",
	"POST /api/stacks/{host}/{name}/entrypoint":                  "owner",
	"POST /api/stacks/{host}/{name}/git/pull":                    "deployer",
	"GET /api/stacks/{host}/{name}/git/push":                     "owner",
	"POST /api/stacks/{host}/{name}/git/push":                    "owner",
	"POST /api/stacks/{host}/{name}/teardown":                    "owner",
	"POST /api/stacks/{host}/{name}/restore-data":                "owner",
	"POST /api/stacks/{host}/{name}/accept-data":                 "owner",
	"GET /api/stacks/{host}/{name}/snapshots":                    "viewer",
	"POST /api/stacks/{host}/{name}/recover":                     "deployer",
	"POST /api/stacks/{host}/{name}/goback":                      "deployer",
	"POST /api/stacks/{host}/{name}/update/pull":                 "deployer",
	"POST /api/stacks/{host}/{name}/up":                          "deployer",
	"POST /api/stacks/{host}/{name}/job":                         "deployer",
	"POST /api/stacks/{host}/{name}/jobs/{job}/run":              "deployer",
	"POST /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/stop":  "deployer",
	"POST /api/stacks/{host}/{name}/jobs/{job}/pause":            "deployer",
	"POST /api/stacks/{host}/{name}/jobs/{job}/resume":           "deployer",
	"POST /api/stacks/{host}/{name}/saves/{service}/pause":       "deployer",
	"POST /api/stacks/{host}/{name}/saves/{service}/resume":      "deployer",
	"GET /api/time-zone":                                         "owner",
	"PUT /api/time-zone":                                         "owner",
	"DELETE /api/time-zone":                                      "owner",
	"GET /api/stacks/{host}/{name}/backup":                       "viewer",
	"GET /api/stacks/{host}/{name}/update-rule":                  "viewer",
	"PUT /api/stacks/{host}/{name}/update-rule":                  "owner",
	"DELETE /api/stacks/{host}/{name}/update-rule":               "owner",
	"POST /web/stacks/{host}/{name}/update-rule":                 "owner",
	"POST /web/stacks/{host}/{name}/update-rule/off":             "owner",
	"POST /web/stacks/{host}/{name}/reliability":                 "owner",
	"POST /api/stacks/{host}/{name}/backup":                      "deployer",
	"GET /web/stacks/{host}/{name}/backups":                      "viewer",
	"GET /web/stacks/{host}/{name}/job-tab":                      "viewer",
	"GET /web/stacks/{host}/{name}/job-tab/{job}/runs/{run}/log": "viewer",
	"POST /web/stacks/{host}/{name}/job-tab/{job}/run":           "deployer",
	"POST /web/stacks/{host}/{name}/job-tab/{job}/stop":          "deployer",
	"POST /web/stacks/{host}/{name}/job-tab/{job}/pause":         "deployer",
	"POST /web/stacks/{host}/{name}/job-tab/{job}/resume":        "deployer",
	"POST /web/stacks/{host}/{name}/save-tab/{service}/pause":    "deployer",
	"POST /web/stacks/{host}/{name}/save-tab/{service}/resume":   "deployer",
	"POST /web/stacks/{host}/{name}/backups/run":                 "deployer",
	"POST /web/stacks/{host}/{name}/backups/destination":         "owner",
	"POST /web/stacks/{host}/{name}/backups/job":                 "owner",
	"POST /api/stacks/{host}/{name}/update":                      "deployer",
	"POST /api/webhooks/deliveries/{id}/redeliver":               "owner",
	"POST /api/webhooks/endpoints":                               "owner",
	"POST /api/webhooks/endpoints/{id}/rotate":                   "owner",
	"POST /api/webhooks/endpoints/{id}/test":                     "owner",
	"POST /api/webhooks/requests/{id}/resolve":                   "owner",
	"POST /api/webhooks/triggers":                                "owner",
	"POST /api/webhooks/triggers/{id}/rotate":                    "owner",
	"POST /hosts/join":                                           "owner",
	"POST /hosts/{id}/name":                                      "owner",
	"POST /hosts/{id}/revoke":                                    "owner",
	"POST /hosts/{id}/upgrade":                                   "owner",
	"POST /settings/backup/run":                                  "owner",
	"POST /settings/metrics-history/clear":                       "owner",
	"POST /settings/metrics-history/keep":                        "owner",
	"POST /api/metrics-history/clear":                            "owner",
	"POST /settings/general":                                     "owner",
	"GET /settings/updates":                                      "owner",
	"POST /settings/updates":                                     "owner",
	"POST /web/stacks/{host}/{name}/updates":                     "deployer",
	"POST /web/stacks/{host}/{name}/version":                     "owner",
	"POST /api/stacks/{host}/{name}/updates":                     "deployer",
	"POST /stacks/{host}/{name}/managed-secrets":                 "owner",
	"POST /stacks/{host}/{name}/managed-secrets/typed":           "owner",
	"POST /stacks/{host}/{name}/variables":                       "owner",
	"POST /variables":                                            "owner",
	"POST /web/containers/{id}/console":                          "owner",
	"POST /web/containers/{id}/restart":                          "deployer",
	"POST /web/containers/{id}/start":                            "deployer",
	"POST /web/containers/{id}/stop":                             "deployer",
	"POST /web/hosts/{host}/containers/{id}/console":             "owner",
	"POST /web/hosts/{host}/containers/{id}/restart":             "deployer",
	"POST /web/hosts/{host}/containers/{id}/start":               "deployer",
	"POST /web/hosts/{host}/containers/{id}/stop":                "deployer",
	"POST /web/hosts/{host}/images/pull":                         "owner",
	"POST /web/hosts/{host}/images/{id}/remove":                  "owner",
	"POST /web/images/pull":                                      "owner",
	"POST /web/recipe-stacks/{id}":                               "owner",
	"POST /web/recipes":                                          "owner",
	"POST /web/stacks":                                           "owner",
	"POST /web/stacks/git":                                       "owner",
	"POST /web/stacks/{host}/{name}/entrypoint":                  "owner",
	"POST /web/stacks/{host}/{name}/files":                       "owner",
	"POST /web/stacks/{host}/{name}/files/upload":                "owner",
	"GET /web/stacks/{host}/{name}/download":                     "deployer",
	"POST /web/stacks/{host}/{name}/fmt":                         "owner",
	"POST /web/stacks/{host}/{name}/git/pull":                    "deployer",
	"POST /web/stacks/{host}/{name}/git/remote":                  "owner",
	"POST /web/stacks/{host}/{name}/git/remote/apply":            "owner",
	"POST /web/stacks/{host}/{name}/host":                        "owner",
	"POST /stacks/{host}/{name}/restore":                         "owner",
	"POST /web/stacks/{host}/{name}/versions/clear":              "owner",
	"POST /web/stacks/{host}/{name}/host/acknowledge":            "owner",
	"POST /web/stacks/{host}/{name}/host/apply":                  "deployer",
	"POST /web/stacks/{host}/{name}/host/kept/remove":            "owner",
	"POST /web/stacks/{host}/{name}/host/update-pull":            "deployer",
	"POST /web/stacks/{host}/{name}/host/cancel":                 "deployer",
	"POST /web/stacks/{host}/{name}/host/discard":                "deployer",
	"POST /web/stacks/{host}/{name}/host/fence":                  "owner",
	"POST /web/stacks/{host}/{name}/host/plan":                   "deployer",
	"POST /web/stacks/{host}/{name}/validate":                    "owner",
	"POST /web/stacks/{host}/{name}/validate/saved":              "deployer",
	"POST /web/stacks/{host}/{name}/propose":                     "deployer",
	"POST /web/stacks/{host}/{name}/propose/check":               "deployer",
	"POST /web/stacks/{host}/{name}/propose/withdraw":            "deployer",
	"PUT /api/recipes/{slug}/":                                   "owner",
	"PUT /api/stacks/{host}/{name}/":                             "owner",
	"PUT /api/stacks/{host}/{name}/files/{filename}/":            "owner",
	"PUT /api/webhooks/endpoints/{id}":                           "owner",
	"PUT /api/webhooks/triggers/{id}":                            "owner",
	"PUT /web/recipes/{slug}":                                    "owner",
	"PUT /web/stacks/{host}/{name}":                              "owner",
	"PUT /web/stacks/{host}/{name}/files/{filename}":             "owner",
	"PUT /web/stacks/{host}/{name}/git":                          "owner",
	"POST /api/stacks/{host}/{name}/plan":                        "deployer",
	"POST /api/stacks/{host}/{name}/apply":                       "deployer",
	"GET /api/stacks/{host}/{name}/requests":                     "viewer",
	"GET /api/stacks/{host}/{name}/requests/{id}":                "viewer",
	"GET /api/stacks/{host}/{name}/jobs":                         "viewer",
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs":              "viewer",
	"GET /api/stacks/{host}/{name}/jobs/{job}/runs/{run}/log":    "viewer",
	"GET /api/stacks/{host}/{name}/containers/{container}/logs":  "viewer",
	"POST /web/compose/several":                                  "owner",
	"POST /web/compose/several/stacks":                           "owner",
	"POST /settings/general/brought-in":                          "owner",

	"GET /stacks/{host}/{name}/change":                         "owner",
	"POST /web/stacks/{host}/{name}/change/push":               "owner",
	"POST /web/stacks/{host}/{name}/change/keep":               "owner",
	"POST /web/stacks/{host}/{name}/change/discard":            "owner",
	"GET /api/stacks/{host}/{name}/change":                     "owner",
	"DELETE /api/stacks/{host}/{name}/change":                  "owner",
	"POST /api/stacks/{host}/{name}/change/push":               "owner",
	"POST /api/stacks/{host}/{name}/change/keep":               "owner",
	"PUT /api/stacks/{host}/{name}/change/files/{filename}":    "owner",
	"DELETE /api/stacks/{host}/{name}/change/files/{filename}": "owner",
}

// Requests answered before chi routing. They are not in the router, so the
// walk cannot see them; each is checked in its own test.
//
//   - POST /hooks/trg_<id>: signed webhook delivery (TestWebhookIngressBypassesOnlyItsPath).
//   - GET /agent/connect: an agent proves its key inside the connection (TestAgentLinkBypassesOnlyItsPath).

// routePath fills a route's parameters for a request.
func routePath(pattern string) string {
	path := regexp.MustCompile(`\{[^}]+\}`).ReplaceAllString(strings.ReplaceAll(pattern, "{host}", "local"), "example")
	path = strings.ReplaceAll(path, "*", "example")
	if path != "/" {
		path = strings.TrimSuffix(path, "/")
	}
	return path
}

func mutatingMethod(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

type classFixture struct {
	s          *Server
	authn      *auth.Authenticator
	owner      principal
	ownerToken string
	password   string
	metricsKey string
}

type principal struct {
	cookie *http.Cookie
	csrf   string
}

var fixtureAddr atomic.Int64

// fixtureRequest gives each request its own address, so sign-in rate limits
// don't decide the test.
func fixtureRequest(method, target string, body string) *http.Request {
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.RemoteAddr = fmt.Sprintf("192.0.2.%d:1234", fixtureAddr.Add(1)%250+1)
	if body != "" {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	return r
}

func newClassFixture(t *testing.T) *classFixture {
	t.Helper()
	root := backupTestRoot(t)
	dataDir := filepath.Join(root, "data")
	testutil.OK(t, os.Mkdir(dataDir, 0700))
	authn, creds, _, err := auth.NewWithCredentials(auth.Config{}, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.DataDir = dataDir
	cfg.BackupDir = filepath.Join(root, "backups")
	cfg.Console = true
	testutil.OK(t, authn.EnablePeople(dataDir))
	f := &classFixture{authn: authn, ownerToken: creds.APIToken, password: creds.Password}
	f.s = newServer(t, Deps{Config: cfg, Auth: authn})
	testutil.OK(t, f.s.switches.Turn(switches.GitAccess, true))
	f.owner = f.signIn(t, creds.User, creds.Password)

	var result auth.CredentialResult
	var mErr error
	h := authn.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		result, mErr = authn.ManageCredentials(r, auth.CredentialChange{Action: auth.CreateMetricsKey, CurrentPassword: creds.Password})
	}))
	r := fixtureRequest(http.MethodPost, "/settings/general", "")
	r.AddCookie(f.owner.cookie)
	r.Header.Set("X-CSRF-Token", f.owner.csrf)
	h.ServeHTTP(httptest.NewRecorder(), r)
	if mErr != nil || result.Token == "" {
		t.Fatalf("metrics key was not created: %v", mErr)
	}
	f.metricsKey = result.Token
	return f
}

func (f *classFixture) signIn(t *testing.T, user, password string) principal {
	t.Helper()
	w := httptest.NewRecorder()
	f.authn.HandleLogin(w, fixtureRequest(http.MethodPost, "/login", url.Values{"user": {user}, "password": {password}}.Encode()))
	var p principal
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			p.cookie = c
		}
	}
	if p.cookie == nil {
		t.Fatalf("sign-in as %s failed: %d", user, w.Code)
	}
	w = httptest.NewRecorder()
	r := fixtureRequest(http.MethodGet, "/", "")
	r.AddCookie(p.cookie)
	f.authn.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.csrf = f.authn.CSRFFor(r)
	})).ServeHTTP(w, r)
	if p.csrf == "" {
		t.Fatalf("no CSRF token for %s", user)
	}
	return p
}

// admits reports whether auth.Middleware passes the request on to the router.
func (f *classFixture) admits(r *http.Request) bool {
	reached := false
	f.authn.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true })).ServeHTTP(httptest.NewRecorder(), r)
	return reached
}

func (f *classFixture) as(p principal, csrf bool, method, path string) *http.Request {
	r := fixtureRequest(method, path, "")
	r.AddCookie(p.cookie)
	if csrf {
		r.Header.Set("X-CSRF-Token", p.csrf)
	}
	return r
}

// withToken sends token as the address takes it: Git's take it as a password.
func withToken(token, method, path string) *http.Request {
	r := fixtureRequest(method, path, "")
	if strings.HasPrefix(path, "/git/") {
		r.SetBasicAuth("git", token)
		return r
	}
	r.Header.Set("Authorization", "Bearer "+token)
	return r
}

func walkRoutes(t *testing.T, s *Server) []string {
	t.Helper()
	var routes []string
	err := chi.Walk(s.mux, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if strings.HasPrefix(route, "/static/") {
			return nil // public files, any method; see TestStaticFilesArePublicOnly
		}
		routes = append(routes, method+" "+route)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(routes)
	return routes
}

var classRank = map[string]auth.Role{"viewer": auth.RoleViewer, "deployer": auth.RoleDeployer, "owner": auth.RoleOwner, "metrics": auth.RoleOwner, "git": auth.RoleDeployer, "git-push": auth.RoleOwner, "token-owner": auth.RoleOwner, "propose": auth.RoleOwner + 1}

func TestEveryRouteIsClassified(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	routes := walkRoutes(t, f.s)
	var missing []string
	for _, route := range routes {
		if _, ok := routeClasses[route]; !ok {
			missing = append(missing, fmt.Sprintf("\t%q: \"owner\",", route))
		}
	}
	if len(missing) > 0 {
		t.Errorf("routes without a class in routeClasses (decide who may use each):\n%s", strings.Join(missing, "\n"))
	}
	for route := range routeClasses {
		if !slices.Contains(routes, route) {
			t.Errorf("routeClasses lists %s, which the router does not serve", route)
		}
	}

	roles := []auth.Role{auth.RoleViewer, auth.RoleDeployer, auth.RoleOwner}
	sessions, tokens := map[auth.Role]principal{}, map[auth.Role]string{}
	for _, role := range roles {
		sessions[role] = f.session(t, "sso:"+role.String(), role)
		tokens[role] = f.token(t, role.String()+"-token", role)
	}
	stack, _ := strings.CutPrefix(routePath("/{name}"), "/")
	// A token that proposes is admitted only to a stack that is there.
	testutil.Create(t, f.s.Stacks, stack, "// walked\n")
	proposer, elsewhere := f.proposeToken(t, "agent", stack), f.proposeToken(t, "another-agent", stack+"-2")

	for _, route := range routes {
		method, pattern, _ := strings.Cut(route, " ")
		class := routeClasses[route]
		public := class == "public"
		need := classRank[class]
		if !public && need == 0 {
			t.Errorf("%s: unknown class %q", route, class)
		}
		switch method {
		case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		default:
			t.Errorf("%s: unexpected method", route)
		}
		path := routePath(pattern)
		check := func(who string, r *http.Request, want bool) {
			t.Helper()
			if got := f.admits(r); got != want {
				t.Errorf("%s %s: admitted %v, want %v", who, route, got, want)
			}
		}

		// The whole server, not only the middleware, refuses a stranger.
		anon := fixtureRequest(method, path, "")
		anon.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, anon)
		if !public && w.Code != http.StatusUnauthorized {
			t.Errorf("anonymous %s: %d, want 401", route, w.Code)
		}
		check("anonymous", fixtureRequest(method, path, ""), public)
		if public {
			continue
		}

		// A change needs the session's CSRF token or a key.
		git := strings.HasPrefix(class, "git")
		// No session reaches what only Git asks for, or what takes an owner's token.
		session := !git && class != "token-owner"
		check("password session", f.as(f.owner, true, method, path), class != "propose" && session)
		for _, role := range roles {
			allowed := role >= need
			name := role.String()
			check(name+" session", f.as(sessions[role], true, method, path), allowed && session)
			check(name+" session without CSRF", f.as(sessions[role], false, method, path), allowed && session && !mutatingMethod(method))
			check(name+" token", withToken(tokens[role], method, path), allowed)
			if !allowed {
				// And the server answers a refusal, not the page.
				for who, r := range map[string]*http.Request{"session": f.as(sessions[role], true, method, path), "token": withToken(tokens[role], method, path)} {
					w := httptest.NewRecorder()
					f.s.router.ServeHTTP(w, r)
					want := http.StatusForbidden
					if who == "session" && git {
						want = http.StatusUnauthorized // it is not a login there
					}
					if w.Code != want {
						t.Errorf("%s %s %s: %d, want %d", name, who, route, w.Code, want)
					}
				}
			}
		}
		check("old API token", withToken(f.ownerToken, method, path), class != "propose")
		check("propose token", withToken(proposer, method, path), class == "propose")
		if class == "propose" && strings.Contains(pattern, "{name}") {
			check("propose token for another stack", withToken(elsewhere, method, path), false)
		}
		check("invalid token", withToken("not-a-token", method, path), false)

		check("metrics key", withToken(f.metricsKey, method, path), class == "metrics")
	}
}

// A parameter's value may hold encoded slashes and dots. The route that the
// request is for still decides who may send it, whatever the path spells once
// decoded.
func TestAParameterDoesNotMakeARouteSigningOut(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	roles := []auth.Role{auth.RoleViewer, auth.RoleDeployer}
	sessions, tokens := map[auth.Role]principal{}, map[auth.Role]string{}
	for _, role := range roles {
		sessions[role] = f.session(t, "sso:"+role.String(), role)
		tokens[role] = f.token(t, role.String()+"-token", role)
	}

	checked := 0
	for _, route := range walkRoutes(t, f.s) {
		method, pattern, _ := strings.Cut(route, " ")
		if routeClasses[route] != "owner" || !mutatingMethod(method) || !strings.HasSuffix(pattern, "}") {
			continue
		}
		checked++
		plain := routePath(pattern)
		odd := plain[:strings.LastIndex(plain, "/")+1] + "x" + strings.Repeat("%2F..", strings.Count(plain, "/")) + "%2Flogout"
		if got := path.Clean(fixtureRequest(method, odd, "").URL.Path); got != "/logout" {
			t.Fatalf("%s: %s cleans to %s", route, odd, got)
		}
		for _, role := range roles {
			for who, r := range map[string]*http.Request{"session": f.as(sessions[role], true, method, odd), "token": withToken(tokens[role], method, odd)} {
				w := httptest.NewRecorder()
				f.s.router.ServeHTTP(w, r)
				if w.Code != http.StatusForbidden {
					t.Errorf("%s %s %s %s: %d, want 403", role, who, method, odd, w.Code)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no route was checked")
	}
}

func TestEveryoneSignedInCanSignOut(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	signOut := func(who string, p principal) {
		t.Helper()
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, f.as(p, true, http.MethodPost, "/logout"))
		if w.Code != http.StatusSeeOther {
			t.Errorf("%s: %d, want 303", who, w.Code)
		}
		if f.admits(f.as(p, true, http.MethodPost, "/logout")) {
			t.Errorf("%s is still signed in", who)
		}
	}
	for _, role := range []auth.Role{auth.RoleViewer, auth.RoleDeployer} {
		signOut(role.String(), f.session(t, "sso:"+role.String(), role))
	}

	// The password's login, once it must have a second factor and has none.
	testutil.OK(t, f.authn.EnableFactors(f.s.Config.DataDir))
	if _, status := f.factor(t, auth.FactorChange{Action: auth.RequireFactor, Password: f.password}); status != http.StatusOK {
		t.Fatal("require a factor:", status)
	}
	// Only the page that adds one tells this login its CSRF token.
	in := httptest.NewRecorder()
	f.authn.HandleLogin(in, fixtureRequest(http.MethodPost, "/login", url.Values{"user": {"admin"}, "password": {f.password}}.Encode()))
	var without principal
	for _, c := range in.Result().Cookies() {
		if c.Name == auth.SessionCookie {
			without.cookie = c
		}
	}
	if without.cookie == nil {
		t.Fatal("sign-in failed:", in.Code)
	}
	r := fixtureRequest(http.MethodGet, "/settings/second-factor", "")
	r.AddCookie(without.cookie)
	f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		without.csrf = f.authn.CSRFFor(r)
	})).ServeHTTP(httptest.NewRecorder(), r)
	if f.admits(f.as(without, true, http.MethodGet, "/stacks")) {
		t.Fatal("a login without its factor opens the stacks")
	}
	signOut("a login without its factor", without)
}

// session signs in as a person of a role.
func (f *classFixture) session(t *testing.T, user string, role auth.Role) principal {
	t.Helper()
	id, err := f.authn.StartSession(user, role)
	if err != nil {
		t.Fatal(err)
	}
	p := principal{cookie: &http.Cookie{Name: auth.SessionCookie, Value: id}}
	r := fixtureRequest(http.MethodGet, "/", "")
	r.AddCookie(p.cookie)
	f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		p.csrf = f.authn.CSRFFor(r)
	})).ServeHTTP(httptest.NewRecorder(), r)
	if p.csrf == "" {
		t.Fatalf("no CSRF token for %s", user)
	}
	return p
}

// asOwner runs do as a change the password's owner sends from a page.
func (f *classFixture) asOwner(do func(r *http.Request)) {
	r := fixtureRequest(http.MethodPost, "/settings/tokens", "")
	r.AddCookie(f.owner.cookie)
	r.Header.Set("X-CSRF-Token", f.owner.csrf)
	f.authn.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { do(r) })).ServeHTTP(httptest.NewRecorder(), r)
}

// token makes a personal API token.
func (f *classFixture) token(t *testing.T, name string, role auth.Role) string {
	t.Helper()
	var secret string
	err := errors.New("not admitted")
	f.asOwner(func(r *http.Request) {
		secret, err = f.authn.CreateToken(r, f.password, name, role, time.Hour)
	})
	if err != nil {
		t.Fatalf("token %s was not made: %v", name, err)
	}
	return secret
}

// proposeToken makes a token that proposes changes for one stack.
func (f *classFixture) proposeToken(t *testing.T, name, stack string) string {
	t.Helper()
	var secret string
	err := errors.New("not admitted")
	f.asOwner(func(r *http.Request) {
		secret, err = f.authn.CreateProposeToken(r, f.password, name, auth.Proposal{Stacks: []auth.BoundStack{{Name: stack, Made: time.Now()}}, Logs: true, New: true}, time.Hour)
	})
	if err != nil {
		t.Fatalf("token %s was not made: %v", name, err)
	}
	return secret
}

// Static files are public and carry nothing private; no other path under
// /static/ reaches a handler that needs a sign-in.
func TestStaticFilesArePublicOnly(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	if !f.admits(fixtureRequest(http.MethodGet, "/static/app.css", "")) {
		t.Fatal("static files need no sign-in")
	}
	for _, path := range []string{"/static/../api/stacks", "/static//../settings", "/static/%2e%2e/api/stacks"} {
		w := httptest.NewRecorder()
		r := fixtureRequest(http.MethodGet, path, "")
		r.Header.Set("Accept", "application/json")
		f.s.router.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s: %d, want 401", path, w.Code)
		}
	}
}

// The webhook ingress is the only POST that skips sign-in, and only for the
// exact trigger path.
func TestWebhookIngressBypassesOnlyItsPath(t *testing.T) {
	t.Parallel()
	id := strings.Repeat("a", 32)
	for path, want := range map[string]bool{
		"/hooks/trg_" + id:                      true,
		"/hooks/trg_" + id + "/":                false,
		"/hooks/trg_" + id[:31]:                 false,
		"/hooks/trg_" + id + "?x=1":             false,
		"/hooks//trg_" + id:                     false,
		"/hooks/trg_" + strings.Repeat("A", 32): false,
	} {
		r := fixtureRequest(http.MethodPost, path, "")
		if got := webhookIngressPath(r); got != want {
			t.Errorf("%s: ingress %v, want %v", path, got, want)
		}
	}
	if webhookIngressPath(fixtureRequest(http.MethodGet, "/hooks/trg_"+id, "")) {
		t.Error("a GET is not a delivery")
	}
}

// The agent link skips sign-in for its one GET; any other method or path goes
// to the router and its sign-in.
func TestAgentLinkBypassesOnlyItsPath(t *testing.T) {
	t.Parallel()
	f := newClassFixture(t)
	var reached atomic.Int32
	f.s = remake(t, f.s, func(d *Deps) {
		d.Links = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached.Add(1)
			w.WriteHeader(http.StatusTeapot)
		})
	})
	for _, tc := range []struct {
		method, path string
		agent        bool
	}{
		{http.MethodGet, agentlink.Path, true},
		{http.MethodPost, agentlink.Path, false},
		{http.MethodGet, agentlink.Path + "/", false},
		{http.MethodGet, agentlink.Path + "/x", false},
	} {
		before := reached.Load()
		r := fixtureRequest(tc.method, tc.path, "")
		r.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		f.s.router.ServeHTTP(w, r)
		if got := reached.Load() != before; got != tc.agent {
			t.Errorf("%s %s: reached the agent handler %v, want %v", tc.method, tc.path, got, tc.agent)
		}
		if !tc.agent && w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s: %d, want 401", tc.method, tc.path, w.Code)
		}
	}
}
