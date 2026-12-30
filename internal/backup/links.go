package backup

import (
	"path"
	"strings"
)

// linkEnd is where a link of a manifest really leads.
type linkEnd struct {
	at string
	// unlisted says the way passes a name the manifest does not list.
	unlisted, inside bool
}

// leftOut names the links a restore does not make: those that lead out of the
// restored directory of their role, or nowhere. Only the manifest is asked.
func leftOut(entries []Entry) []string {
	listed := make(map[string]Entry, len(entries))
	for _, e := range entries {
		listed[e.Path] = e
	}
	ends := map[string]linkEnd{}
	var follow func(Entry) linkEnd
	follow = func(link Entry) linkEnd {
		// A link met again on its own way still has the empty end: a circle.
		if end, met := ends[link.Path]; met {
			return end
		}
		ends[link.Path] = linkEnd{}
		role, _, below := strings.Cut(link.Path, "/")
		if !below || link.Target == "" || path.IsAbs(link.Target) {
			return linkEnd{}
		}
		end := linkEnd{at: path.Dir(link.Path), inside: true}
		for _, name := range strings.Split(link.Target, "/") {
			switch name {
			case "", ".":
			case "..":
				// An unlisted name may be another spelling of a link, where the
				// file system ignores case, so the folder above it is not known.
				if end.unlisted || end.at == role {
					return linkEnd{}
				}
				end.at = path.Dir(end.at)
			default:
				end.at += "/" + name
				e, ok := listed[end.at]
				if !ok {
					end.unlisted = true
				} else if e.Type == typeSymlink {
					through := follow(e)
					if !through.inside {
						return linkEnd{}
					}
					end.at, end.unlisted = through.at, end.unlisted || through.unlisted
				}
			}
		}
		ends[link.Path] = end
		return end
	}
	var names []string
	for _, e := range entries {
		if e.Type == typeSymlink && !follow(e).inside {
			names = append(names, e.Path)
		}
	}
	return names
}
