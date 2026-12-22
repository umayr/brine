package agentcmd

import (
	"bytes"
	"encoding/json"
	"github.com/umayr/brine/dill/internal/hostagent"
	"math/bits"
)

const maxMetricInterfaces = 64
const maxSafeMetricInteger = 1<<53 - 1

type metricCPUStats struct {
	CPUUsage struct {
		Total json.RawMessage `json:"total_usage"`
	} `json:"cpu_usage"`
	System json.RawMessage `json:"system_cpu_usage"`
	Cores  json.RawMessage `json:"online_cpus"`
}

// projectContainerMetricValues only interprets values. The caller must enforce
// the upstream byte limit and independently verify container identity and time.
func projectContainerMetricValues(body []byte) hostagent.ContainerMetricValues {
	var stats struct {
		CPU      json.RawMessage `json:"cpu_stats"`
		Previous json.RawMessage `json:"precpu_stats"`
		Memory   json.RawMessage `json:"memory_stats"`
		Networks json.RawMessage `json:"networks"`
	}
	if json.Unmarshal(body, &stats) != nil {
		return hostagent.ContainerMetricValues{}
	}
	var values hostagent.ContainerMetricValues
	var cpu, prev metricCPUStats
	if json.Unmarshal(stats.CPU, &cpu) == nil && json.Unmarshal(stats.Previous, &prev) == nil {
		values.CPUBasisPoints = metricCPUPercent(cpu, prev)
	}
	var memory struct {
		Usage json.RawMessage `json:"usage"`
	}
	if json.Unmarshal(stats.Memory, &memory) == nil {
		if value, ok := metricUint(memory.Usage); ok {
			values.MemoryUsageBytes = &value
		}
	}
	values.NetworkRxBytes, values.NetworkTxBytes = metricNetworkBytes(stats.Networks)
	return values
}

func metricUint(raw json.RawMessage) (uint64, bool) {
	var value *uint64
	err := json.Unmarshal(raw, &value)
	if err != nil || value == nil {
		return 0, false
	}
	return *value, true
}

func metricCPUPercent(cpu, prev metricCPUStats) *uint64 {
	current, currentOK := metricUint(cpu.CPUUsage.Total)
	previous, previousOK := metricUint(prev.CPUUsage.Total)
	system, systemOK := metricUint(cpu.System)
	priorSystem, priorOK := metricUint(prev.System)
	cores, coresOK := metricUint(cpu.Cores)
	if !currentOK || !previousOK || !systemOK || !priorOK || !coresOK || cores == 0 || current < previous || system <= priorSystem {
		return nil
	}
	delta, systemDelta := current-previous, system-priorSystem
	if delta > systemDelta {
		return nil
	}
	// Divide the exact 128-bit product first, then scale its quotient and
	// remainder separately. The remainder is strictly below systemDelta.
	hi, lo := bits.Mul64(delta, cores)
	quotient, remainder := bits.Div64(hi, lo, systemDelta)
	if quotient > maxSafeMetricInteger/10000 {
		return nil
	}
	hi, lo = bits.Mul64(remainder, 10000)
	fraction, _ := bits.Div64(hi, lo, systemDelta)
	result := quotient*10000 + fraction
	if result > maxSafeMetricInteger {
		return nil
	}
	return &result
}

func metricNetworkBytes(raw json.RawMessage) (rx, tx *uint64) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil, nil
	}
	seen := make(map[string]struct{})
	var rxTotal, txTotal uint64
	rxOK, txOK := true, true
	for dec.More() {
		if len(seen) == maxMetricInterfaces {
			return nil, nil
		}
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, nil
		}
		if _, exists := seen[name]; exists {
			return nil, nil
		}
		seen[name] = struct{}{}
		var entry json.RawMessage
		if dec.Decode(&entry) != nil {
			return nil, nil
		}
		var counters struct {
			Rx json.RawMessage `json:"rx_bytes"`
			Tx json.RawMessage `json:"tx_bytes"`
		}
		if entry[0] != '{' || json.Unmarshal(entry, &counters) != nil {
			return nil, nil
		}
		rxTotal, rxOK = addMetricCounter(rxTotal, rxOK, counters.Rx)
		txTotal, txOK = addMetricCounter(txTotal, txOK, counters.Tx)
	}
	if close, err := dec.Token(); err != nil || close != json.Delim('}') || len(seen) == 0 {
		return nil, nil
	}
	if rxOK {
		rx = &rxTotal
	}
	if txOK {
		tx = &txTotal
	}
	return rx, tx
}

func addMetricCounter(total uint64, valid bool, raw json.RawMessage) (uint64, bool) {
	value, ok := metricUint(raw)
	sum, carry := bits.Add64(total, value, 0)
	return sum, valid && ok && carry == 0
}
