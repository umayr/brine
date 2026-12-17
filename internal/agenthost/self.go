package agenthost

import (
	"bufio"
	"os"
	"regexp"
	"strings"
)

// Both engines mount these files into a container from a folder named after it:
// Docker's containers/<id> and Podman's overlay-containers/<id>/userdata.
var ownContainerFolder = regexp.MustCompile(`containers/([0-9a-f]{64})/`)

// OwnContainerID returns the ID of the container this process runs in, read
// from a mountinfo file such as /proc/self/mountinfo, or "" if it can't tell.
func OwnContainerID(mountinfo string) string {
	file, err := os.Open(mountinfo)
	if err != nil {
		return ""
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		// mount ID, parent ID, device, root, mount point, ...
		fields := strings.Fields(lines.Text())
		if len(fields) < 5 {
			continue
		}
		switch fields[4] {
		case "/etc/hostname", "/etc/hosts", "/etc/resolv.conf":
			if found := ownContainerFolder.FindStringSubmatch(fields[3]); found != nil {
				return found[1]
			}
		}
	}
	return ""
}
