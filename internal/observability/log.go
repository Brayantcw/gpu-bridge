package observability

import (
	"encoding/json"
	"strings"
	"time"
)

type reading struct {
	at          time.Time
	utilization float64
	memoryMiB   float64
}

// ObserveLog accepts only explicitly marked telemetry. No raw log text is retained.
func ObserveLog(namespace, uid, message string) {
	payload, ok := strings.CutPrefix(message, "GPU_BRIDGE_METRICS ")
	if !ok || uid == "" || namespace == "" || len(payload) > 1024 {
		return
	}
	var in struct {
		Utilization *float64 `json:"utilization"`
		MemoryMiB   *float64 `json:"memoryMiB"`
	}
	if json.Unmarshal([]byte(payload), &in) != nil ||
		in.Utilization == nil || *in.Utilization < 0 || *in.Utilization > 100 ||
		in.MemoryMiB == nil || *in.MemoryMiB < 0 || *in.MemoryMiB > 1<<20 {
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.logs[namespace] == nil {
		state.logs[namespace] = make(map[string]reading)
	}
	state.logs[namespace][uid] = reading{time.Now(), *in.Utilization, *in.MemoryMiB}
}

// EndLog withdraws the last reading on stream close, including cancellation.
func EndLog(namespace, uid string) {
	state.mu.Lock()
	defer state.mu.Unlock()
	delete(state.logs[namespace], uid)
	if len(state.logs[namespace]) == 0 {
		delete(state.logs, namespace)
	}
}

func aggregate(samples map[string]reading, now time.Time) values {
	var util, mib float64
	for uid, sample := range samples {
		if now.Sub(sample.at) >= 2*time.Minute {
			delete(samples, uid)
			continue
		}
		util += sample.utilization
		mib += sample.memoryMiB
	}
	n := float64(len(samples))
	if n == 0 {
		return nil
	}
	return values{utilization: util / n, memory: mib * (1 << 20), reporting: n}
}
