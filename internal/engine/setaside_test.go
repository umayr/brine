package engine

import "testing"

func TestSetAside(t *testing.T) {
	old := ContainerInfo{Name: "demo-web-1.dill-previous", Stack: "demo", Image: "web:1", ImageID: "sha256:aaaaaaaaaaaabbbb"}
	stopped := ContainerInfo{Name: "demo-db-1.dill-previous-stopped", Stack: "demo", ImageID: "sha256:cccccccccccc"}
	current := ContainerInfo{Name: "demo-web-1", Stack: "demo", ImageID: "sha256:dddddddddddd"}
	stray := ContainerInfo{Name: "mine.dill-previous", ImageID: "sha256:eeeeeeeeeeee"}
	if !SetAside(old) || !SetAside(stopped) || SetAside(current) || SetAside(stray) {
		t.Fatal("set aside was not told apart")
	}
	kept := ContainerInfo{Name: "shop-web-1.dill-taken-over", ImageID: "sha256:ffffffffffff"}
	all := []ContainerInfo{old, current, stray, kept}
	for _, image := range []string{"sha256:aaaaaaaaaaaabbbb", "aaaaaaaaaaaa", "web:1", "ffffffffffff"} {
		if !SetAsideUses(all, image) {
			t.Errorf("%s is in use", image)
		}
	}
	for _, image := range []string{"dddddddddddd", "eeeeeeeeeeee", "aaa"} {
		if SetAsideUses(all, image) {
			t.Errorf("%s is not held by a set-aside container", image)
		}
	}
}
