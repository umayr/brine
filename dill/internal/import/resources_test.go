package importer

import (
	"strings"
	"testing"
)

func TestResourceFieldsRender(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"mem 1536m", "mem_limit: 1536m", "memLimit = 1536.mib"},
		{"mem 1g", "mem_limit: 1g", "memLimit = 1.gib"},
		{"mem 256m", "mem_limit: 256m", "memLimit = 256.mib"},
		{"mem 2g", "mem_limit: 2g", "memLimit = 2.gib"},
		{"mem 3g", "mem_limit: 3g", "memLimit = 3.gib"},
		{"mem 4g", "mem_limit: 4g", "memLimit = 4.gib"},
		{"mem 512m", "mem_limit: 512m", "memLimit = 512.mib"},
		{"mem 768m", "mem_limit: 768m", "memLimit = 768.mib"},
		{"mem 7g", "mem_limit: 7g", "memLimit = 7.gib"},
		{"mem 1.5g", "mem_limit: 1.5g", "memLimit = 1536.mib"},
		{"mem upper and ib", "mem_limit: 2GiB", "memLimit = 2.gib"},
		{"mem bytes", "mem_limit: 8388608b\n    mem_reservation: 100k", "memLimit = 8.mib"},
		{"mem int", "mem_limit: 8388609", "memLimit = 8388609.b"},
		{"mem tib", "mem_limit: 1t", "memLimit = 1.tib"},
		{"reservation", "mem_limit: 1g\n    mem_reservation: 512m", "memReservation = 512.mib"},
		{"reservation kib", "mem_reservation: 100k", "memReservation = 100.kib"},
		{"cpus 0.25", "cpus: 0.25", "cpus = 0.25"},
		{"cpus 0.5", "cpus: 0.5", "cpus = 0.5"},
		{"cpus 1", "cpus: 1", "cpus = 1\n"},
		{"cpus 2", "cpus: 2", "cpus = 2\n"},
		{"cpus 6.0", "cpus: 6.0", "cpus = 6\n"},
		{"cpus string", "cpus: \"1.50\"", "cpus = 1.5\n"},
		{"cpus .5", "cpus: \".5\"", "cpus = 0.5\n"},
		{"cpu_shares", "cpu_shares: 512", "cpuShares = 512"},
		{"pids 64", "pids_limit: 64", "pidsLimit = 64"},
		{"pids 256", "pids_limit: 256", "pidsLimit = 256"},
		{"pids 512", "pids_limit: 512", "pidsLimit = 512"},
		{"pids unlimited", "pids_limit: -1", "pidsLimit = -1"},
		{"init", "init: true", "init = true"},
		{"init false", "init: false", "init = false"},
		{"privileged", "privileged: true", "privileged = true"},
		{"cap NET_ADMIN", "cap_add: [NET_ADMIN]", `capAdd { "NET_ADMIN" }`},
		{"cap NET_BIND_SERVICE", "cap_add: [NET_BIND_SERVICE]", `capAdd { "NET_BIND_SERVICE" }`},
		{"cap normalized", "cap_add: [CAP_net_admin, sys_time]", `capAdd { "NET_ADMIN"; "SYS_TIME" }`},
		{"cap dangerous", "cap_add: [SYS_ADMIN]", `capAdd { "SYS_ADMIN" }`},
		{"cpuset list", "cpuset: \"12,13,14,15\"", "cpuset { 12; 13; 14; 15 }"},
		{"cpuset range", "cpuset: \"8-15\"", "cpuset { new CpuRange { first = 8; last = 15 } }"},
		{"cpuset mixed order", "cpuset: \"8-15,5,0-3\"", "cpuset { new CpuRange { first = 8; last = 15 }; 5; new CpuRange { first = 0; last = 3 } }"},
		{"cpuset single", "cpuset: \"3\"", "cpuset { 3 }"},
		{"device dri", "devices: [\"/dev/dri:/dev/dri\"]", `new Device { hostPath = "/dev/dri" }`},
		{"device kmsg", "devices: [\"/dev/kmsg:/dev/kmsg\"]", `new Device { hostPath = "/dev/kmsg" }`},
		{"device tun", "devices: [\"/dev/net/tun:/dev/net/tun\"]", `new Device { hostPath = "/dev/net/tun" }`},
		{"device host only", "devices: [\"/dev/fuse\"]", `new Device { hostPath = "/dev/fuse" }`},
		{"device remap", "devices: [\"/dev/sda:/dev/xvdc\"]", `new Device { hostPath = "/dev/sda"; containerPath = "/dev/xvdc" }`},
		{"device perms order", "devices: [\"/dev/sda:/dev/xvdc:mrw\"]", `new Device { hostPath = "/dev/sda"; containerPath = "/dev/xvdc" }`},
		{"device perms wr", "devices: [\"/dev/sda:/dev/sda:wr\"]", `new Device { hostPath = "/dev/sda"; permissions = "rw" }`},
		{"device CDI", "devices: [\"nvidia.com/gpu=all\"]", `gpus = "all"`},
		{"device CDI beside a path", "devices: [\"/dev/fuse\", \"nvidia.com/gpu=0\", \"nvidia.com/gpu=1:0\"]", `gpus { "0"; "1:0" }`},
		{"gpus all", "gpus: all", `gpus = "all"`},
		{"gpus count", "gpus: [{count: 2}]", "gpus = 2\n"},
		{"gpus count all", "gpus: [{driver: nvidia, count: all}]", `gpus = "all"`},
		{"gpus no count", "gpus: [{driver: nvidia, capabilities: [gpu]}]", `gpus = "all"`},
		{"gpus ids", "gpus: [{device_ids: [\"0\", \"GPU-3a23c669-1f69\"]}]", `gpus { "0"; "GPU-3a23c669-1f69" }`},
		{"gpus reserved", "deploy: {resources: {reservations: {devices: [{driver: nvidia, count: 1, capabilities: [gpu]}]}}}", "gpus = 1\n"},
		{"gpus reserved beside limits", "deploy: {resources: {limits: {memory: 1g}, reservations: {devices: [{capabilities: [gpu]}]}}}", "memLimit = 1.gib"},
		{"gpu capabilities", "gpus: [{capabilities: [gpu, compute, video]}]", `["NVIDIA_DRIVER_CAPABILITIES"] = "compute,video"`},
		{"gpu capabilities twice", "environment: {NVIDIA_DRIVER_CAPABILITIES: video}\n    gpus: [{capabilities: [gpu, video]}]", `["NVIDIA_DRIVER_CAPABILITIES"] = "video"`},
		{"gpu runtime", "runtime: nvidia\n    gpus: all", `gpus = "all"`},
		{"device perms r", "devices: [\"/dev/sda:/dev/xvdc:r\"]", `permissions = "r" }`},
	} {
		out, err := convertService(t, "    "+tc.body+"\n")
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if !strings.Contains(out, tc.want) {
			t.Errorf("%s: missing %q in\n%s", tc.name, tc.want, out)
		}
	}
	out, _ := convertService(t, "    privileged: false\n")
	if strings.Contains(out, "privileged") {
		t.Errorf("privileged false should be omitted:\n%s", out)
	}
}

func TestResourceFieldsReject(t *testing.T) {
	for name, body := range map[string]string{
		"mem zero":                "mem_limit: 0",
		"mem negative":            "mem_limit: -1",
		"mem fractional":          "mem_limit: 1.5b",
		"mem fractional kib":      "mem_limit: 6.0000001m",
		"mem float":               "mem_limit: 1.5",
		"mem bad unit":            "mem_limit: 5x",
		"mem empty":               "mem_limit: \"\"",
		"mem below minimum":       "mem_limit: 5m",
		"mem overflow":            "mem_limit: 99999p",
		"mem interpolation":       "mem_limit: \"${M}\"",
		"mem bool":                "mem_limit: true",
		"reservation zero":        "mem_reservation: 0",
		"reservation > limit":     "mem_limit: 512m\n    mem_reservation: 1g",
		"cpus zero":               "cpus: 0",
		"cpus small":              "cpus: 0.001",
		"cpus negative":           "cpus: -1",
		"cpus exponent":           "cpus: 1e1",
		"cpus text":               "cpus: abc",
		"cpus interpolation":      "cpus: \"${C}\"",
		"cpus bool":               "cpus: true",
		"shares low":              "cpu_shares: 1",
		"shares high":             "cpu_shares: 262145",
		"shares float":            "cpu_shares: 2.5",
		"shares string":           "cpu_shares: \"512\"",
		"pids zero":               "pids_limit: 0",
		"pids below -1":           "pids_limit: -2",
		"pids string":             "pids_limit: \"64\"",
		"init string":             "init: \"true\"",
		"privileged string":       "privileged: \"true\"",
		"privileged int":          "privileged: 1",
		"cap ALL":                 "cap_add: [ALL]",
		"cap CAP_ALL":             "cap_add: [CAP_ALL]",
		"cap unknown":             "cap_add: [NOPE]",
		"cap duplicate":           "cap_add: [NET_ADMIN, CAP_net_admin]",
		"cap empty":               "cap_add: []",
		"cap scalar":              "cap_add: NET_ADMIN",
		"cap interpolation":       "cap_add: [\"${C}\"]",
		"cap non-string":          "cap_add: [1]",
		"cpuset empty":            "cpuset: \"\"",
		"cpuset malformed":        "cpuset: \"0-\"",
		"cpuset descending":       "cpuset: \"5-2\"",
		"cpuset trailing":         "cpuset: \"1,\"",
		"cpuset space":            "cpuset: \"1, 2\"",
		"cpuset letters":          "cpuset: \"a\"",
		"cpuset negative":         "cpuset: \"-1\"",
		"cpuset int":              "cpuset: 1",
		"device CDI other":        "devices: [\"vendor.com/net=all\"]",
		"device CDI all and 0":    "devices: [\"nvidia.com/gpu=all\", \"nvidia.com/gpu=0\"]",
		"device CDI and gpus":     "devices: [\"nvidia.com/gpu=all\"]\n    gpus: all",
		"gpus number":             "gpus: 1",
		"gpus empty":              "gpus: []",
		"gpus two requests":       "gpus: [{count: 1}, {count: 1}]",
		"gpus zero":               "gpus: [{count: 0}]",
		"gpus count and ids":      "gpus: [{count: 1, device_ids: [\"0\"]}]",
		"gpus ids empty":          "gpus: [{device_ids: []}]",
		"gpus id twice":           "gpus: [{device_ids: [\"0\", \"0\"]}]",
		"gpus variable":           "gpus: [{device_ids: [\"${GPU}\"]}]",
		"gpus driver":             "gpus: [{driver: amd}]",
		"gpus capability":         "gpus: [{capabilities: [tpu]}]",
		"gpus options":            "gpus: [{options: {a: b}}]",
		"gpus twice":              "gpus: all\n    deploy: {resources: {reservations: {devices: [{capabilities: [gpu]}]}}}",
		"gpu capabilities differ": "environment: {NVIDIA_DRIVER_CAPABILITIES: all}\n    gpus: [{capabilities: [gpu, video]}]",
		"runtime alone":           "runtime: nvidia",
		"runtime other":           "runtime: kata\n    gpus: all",
		"device relative":         "devices: [\"dri\"]",
		"device outside dev":      "devices: [\"/etc/passwd\"]",
		"device dev itself":       "devices: [\"/dev\"]",
		"device unnormalized":     "devices: [\"/dev/../etc/x\"]",
		"device trailing":         "devices: [\"/dev/dri/\"]",
		"device rel container":    "devices: [\"/dev/dri:dri\"]",
		"device perms dup":        "devices: [\"/dev/dri:/dev/dri:rr\"]",
		"device perms letter":     "devices: [\"/dev/dri:/dev/dri:rx\"]",
		"device perms empty":      "devices: [\"/dev/dri:/dev/dri:\"]",
		"device too many":         "devices: [\"/dev/dri:/dev/dri:rw:x\"]",
		"device dup target":       "devices: [\"/dev/a:/dev/x\", \"/dev/b:/dev/x\"]",
		"device dup host":         "devices: [\"/dev/a\", \"/dev/a\"]",
		"device empty":            "devices: []",
		"device interpolation":    "devices: [\"${D}\"]",
		"device map":              "devices: [{source: /dev/dri}]",
	} {
		_, err := convertService(t, "    "+body+"\n")
		if err == nil || !strings.Contains(err.Error(), "compose line") {
			t.Errorf("%s: expected line-numbered error, got %v", name, err)
		}
	}
}

func TestResourceDiagnosticsDoNotIncludeInput(t *testing.T) {
	for _, body := range []string{
		"mem_limit: secret_value", "cpus: secret_value", "cpuset: secret_value",
		"cap_add: [secret_value]", "devices: [secret_value]", "devices: [/dev/secret_value:/dev/x:z]",
		"devices: [/secret_value]", "devices: [nvidia.com/gpu=secret_value]", "gpus: secret_value", "gpus: [{driver: secret_value}]",
		"gpus: [{count: secret_value}]", "gpus: [{device_ids: [secret_value]}]", "gpus: [{capabilities: [secret_value]}]", "runtime: secret_value",
	} {
		_, err := convertService(t, "    "+body+"\n")
		if err == nil || strings.Contains(err.Error(), "secret_value") {
			t.Errorf("%s: diagnostic leaked input or was accepted: %v", body, err)
		}
	}
}
