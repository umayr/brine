//go:build integration

package integration

import (
	"fmt"
	"os/exec"
	"testing"
)

// A job's command follows the image's entrypoint; its own entrypoint replaces it.
func TestJobEntrypoint(t *testing.T) {
	s := newJobStack(t, "dill-jobentry")
	image := "localhost/" + s.stack + ":latest"
	// The image's entrypoint fails whatever follows it.
	buildImage(t, s.engine, image, `FROM docker.io/library/busybox:1.36
ENTRYPOINT ["false"]
`)
	write := func(entrypoint string) {
		s.write(t, "", fmt.Sprintf(`   ["seed"] {
     image = %q
     %s
     command = List("exit 0")
   }`, image, entrypoint))
	}
	cleanupStack(t, s.bin, s.cfg, s.stack)

	write("")
	if out, err := exec.Command(s.bin, s.args("up")...).CombinedOutput(); err == nil {
		t.Fatalf("the image's entrypoint was not run: %s", out)
	}
	write(`entrypoint = List("sh", "-c")`)
	runDill(t, true, s.bin, s.args("up")...)
	runDillDown(t, s.engine, s.stack, s.bin, s.args("down")...)
}
