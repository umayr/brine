package engine

import (
	"fmt"
	"testing"
)

func TestParseRoutes(t *testing.T) {
	// As the kernel writes it on a little-endian machine.
	const table = `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
eth0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
eth0	0001A8C0	00000000	0001	0	0	100	00FFFFFF	0	0	0
`
	routes, err := parseRoutes(table)
	if err != nil || fmt.Sprint(routes) != "[{192.168.1.0/24 eth0}]" {
		t.Fatalf("%v, %v", routes, err)
	}
	for _, bad := range []string{"", "cat: no such file", table + "eth1 zz\n"} {
		if _, err := parseRoutes(bad); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
}
