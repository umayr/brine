package agentcmd

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestProjectContainerMetricValues(t *testing.T) {
	cpu := func(current, previous, system, priorSystem, cores string) string {
		return fmt.Sprintf(`"cpu_stats":{"cpu_usage":{"total_usage":%s},"system_cpu_usage":%s,"online_cpus":%s},"precpu_stats":{"cpu_usage":{"total_usage":%s},"system_cpu_usage":%s}`, current, system, cores, previous, priorSystem)
	}
	interfaces := make([]string, maxMetricInterfaces+1)
	for i := range interfaces {
		interfaces[i] = fmt.Sprintf(`"eth%d":{"rx_bytes":0,"tx_bytes":1}`, i)
	}
	for _, tc := range []struct {
		name, input, cpu, memory, rx, tx string
	}{
		{"measured", cpu("15", "10", "21", "5", "4") + `,"memory_stats":{"usage":18446744073709551615},"networks":{"eth0":{"rx_bytes":0,"tx_bytes":1},"eth1":{"rx_bytes":0,"tx_bytes":2}}`, "12500", `"18446744073709551615"`, `"0"`, `"3"`},
		{"zero", cpu("10", "10", "21", "5", "4") + `,"memory_stats":{"usage":0}`, "0", `"0"`, "null", "null"},
		{"round down", cpu("3", "2", "5", "2", "1"), "3333", "null", "null", "null"},
		{"wide intermediate", cpu("18446744073709551615", "0", "18446744073709551615", "0", "4"), "40000", "null", "null", "null"},
		{"unsafe CPU", cpu("18446744073709551615", "0", "18446744073709551615", "0", "18446744073709551615"), "null", "null", "null", "null"},
		{"reset", cpu("9", "10", "21", "5", "4"), "null", "null", "null", "null"},
		{"system reset", cpu("10", "9", "5", "21", "4"), "null", "null", "null", "null"},
		{"system unchanged", cpu("10", "9", "5", "5", "4"), "null", "null", "null", "null"},
		{"inconsistent deltas", cpu("10", "0", "5", "0", "4"), "null", "null", "null", "null"},
		{"zero cores", cpu("10", "9", "21", "5", "0"), "null", "null", "null", "null"},
		{"missing CPU counter", cpu("10", "null", "21", "5", "4"), "null", "null", "null", "null"},
		{"invalid fields independent", `"cpu_stats":false,"memory_stats":{"usage":-1},"networks":{"eth0":{"rx_bytes":"1","tx_bytes":0}}`, "null", "null", "null", `"0"`},
		{"network overflow", `"networks":{"eth0":{"rx_bytes":18446744073709551615,"tx_bytes":3},"eth1":{"rx_bytes":1,"tx_bytes":4}}`, "null", "null", "null", `"7"`},
		{"missing direction", `"networks":{"eth0":{"rx_bytes":0,"tx_bytes":null}}`, "null", "null", `"0"`, "null"},
		{"malformed entry", `"networks":{"eth0":false}`, "null", "null", "null", "null"},
		{"duplicate interface", `"networks":{"eth0":{"rx_bytes":0,"tx_bytes":0},"eth\u0030":{"rx_bytes":0,"tx_bytes":0}}`, "null", "null", "null", "null"},
		{"empty networks", `"networks":{}`, "null", "null", "null", "null"},
		{"interface limit", `"networks":{` + strings.Join(interfaces[:maxMetricInterfaces], ",") + "}", "null", "null", `"0"`, `"64"`},
		{"too many interfaces", `"networks":{` + strings.Join(interfaces, ",") + "}", "null", "null", "null", "null"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := json.Marshal(projectContainerMetricValues([]byte("{" + tc.input + "}")))
			want := fmt.Sprintf(`{"cpuBasisPoints":%s,"memoryUsageBytes":%s,"networkRxBytes":%s,"networkTxBytes":%s}`, tc.cpu, tc.memory, tc.rx, tc.tx)
			if err != nil || string(got) != want {
				t.Fatalf("got %s (%v); want %s", got, err, want)
			}
		})
	}
}
