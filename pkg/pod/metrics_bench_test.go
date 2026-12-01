package pod

import (
	"encoding/json"
	"os"
	"sync"
	"testing"

	"github.com/rs/zerolog"
)

// syntheticStatsSummary builds a stats-summary JSON payload with numPods
// pods, each with 2 containers and 2 volumes, exercising every metric path
// in SetMetrics when all feature flags are on.
func syntheticStatsSummary(numPods int) []byte {
	type podRef struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	}
	type ephemeral struct {
		AvailableBytes float64 `json:"availableBytes"`
		CapacityBytes  float64 `json:"capacityBytes"`
		UsedBytes      float64 `json:"usedBytes"`
		Inodes         float64 `json:"inodes"`
		InodesFree     float64 `json:"inodesFree"`
		InodesUsed     float64 `json:"inodesUsed"`
	}
	type container struct {
		Name   string `json:"name"`
		Rootfs struct {
			UsedBytes      int `json:"usedBytes"`
			AvailableBytes int `json:"availableBytes"`
			CapacityBytes  int `json:"capacityBytes"`
			Inodes         int `json:"inodes"`
			InodesFree     int `json:"inodesFree"`
			InodesUsed     int `json:"inodesUsed"`
		} `json:"rootfs"`
		Logs struct {
			UsedBytes      int `json:"usedBytes"`
			AvailableBytes int `json:"availableBytes"`
			CapacityBytes  int `json:"capacityBytes"`
			Inodes         int `json:"inodes"`
			InodesFree     int `json:"inodesFree"`
			InodesUsed     int `json:"inodesUsed"`
		} `json:"logs"`
	}
	type volume struct {
		Name      string `json:"name"`
		UsedBytes int    `json:"usedBytes"`
	}
	type pod struct {
		PodRef           podRef      `json:"podRef"`
		EphemeralStorage ephemeral   `json:"ephemeral-storage"`
		Containers       []container `json:"containers"`
		Volumes          []volume    `json:"volume"`
	}
	type summary struct {
		Node struct {
			NodeName string `json:"nodeName"`
		} `json:"node"`
		Pods []pod `json:"pods"`
	}

	s := summary{}
	s.Node.NodeName = "bench-node"
	for i := 0; i < numPods; i++ {
		p := pod{
			PodRef: podRef{Name: "pod-" + itoa(i), Namespace: "ns"},
			EphemeralStorage: ephemeral{
				AvailableBytes: 1000, CapacityBytes: 2000, UsedBytes: 500,
				Inodes: 100, InodesFree: 50, InodesUsed: 50,
			},
			Volumes: []volume{
				{Name: "vol1", UsedBytes: 100},
				{Name: "vol2", UsedBytes: 200},
			},
		}
		for c := 0; c < 2; c++ {
			p.Containers = append(p.Containers, container{Name: "c" + itoa(c)})
		}
		s.Pods = append(s.Pods, p)
	}
	b, _ := json.Marshal(s)
	return b
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[pos:])
}

// BenchmarkSetMetrics benchmarks the pod SetMetrics hot path with all
// feature flags enabled, exercising every gauge vec. Run with:
//
//	go test ./pkg/pod/ -bench=BenchmarkSetMetrics -benchmem -count=5
func BenchmarkSetMetrics(b *testing.B) {
	// Ensure gauges are registered.
	// Reuse the existing test helper that initializes pod gauges.
	initGaugesForBench()

	lookup := make(map[string]pod)
	cr := Collector{
		containerVolumeUsage:            true,
		containerLimitsPercentage:       true,
		containerVolumeLimitsPercentage: true,
		containerRootfsUsage:            true,
		containerLogsUsage:              true,
		podUsage:                        true,
		inodes:                          true,
		lookup:                          &lookup,
		lookupMutex:                     nil,
	}

	// Populate the lookup so the volume/limit paths run.
	lookup[podKey("ns", "pod-0")] = pod{containers: []container{
		{name: "c0", limit: 2 * 1024 * 1024 * 1024, emptyDirVolumes: []emptyDirVolumes{
			{name: "vol1", mountPath: "/vol1", sizeLimit: 1 * 1024 * 1024 * 1024},
			{name: "vol2", mountPath: "/vol2", sizeLimit: 1 * 1024 * 1024 * 1024},
		}},
		{name: "c1", limit: 2 * 1024 * 1024 * 1024, emptyDirVolumes: []emptyDirVolumes{
			{name: "vol1", mountPath: "/vol1", sizeLimit: 1 * 1024 * 1024 * 1024},
			{name: "vol2", mountPath: "/vol2", sizeLimit: 1 * 1024 * 1024 * 1024},
		}},
	}}
	// Ensure lookupMutex is non-nil.
	cr.lookupMutex = &sync.RWMutex{}

	volumes := []Volume{
		{Name: "vol1", UsedBytes: 100},
		{Name: "vol2", UsedBytes: 200},
	}
	containers := []ContainerStats{
		{Name: "c0", Rootfs: FsStats{UsedBytes: 100, AvailableBytes: 900, CapacityBytes: 1000, Inodes: 100, InodesFree: 50, InodesUsed: 50}, Logs: FsStats{UsedBytes: 50, AvailableBytes: 950, CapacityBytes: 1000}},
		{Name: "c1", Rootfs: FsStats{UsedBytes: 200, AvailableBytes: 800, CapacityBytes: 1000, Inodes: 100, InodesFree: 50, InodesUsed: 50}, Logs: FsStats{UsedBytes: 60, AvailableBytes: 940, CapacityBytes: 1000}},
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		cr.SetMetrics("pod-0", "ns", "bench-node", 500, 1000, 2000, 100, 50, 50, volumes, containers)
	}
}

func initGaugesForBench() {
	// Trigger createMetrics via NewCollector if gauges aren't registered yet.
	// Set DEPLOY_TYPE=Deployment to avoid the os.Exit guard that requires
	// CURRENT_NODE_NAME in DaemonSet mode (same pattern as node tests'
	// initPodGauges).
	if podGaugeVec != nil {
		return
	}
	os.Setenv("DEPLOY_TYPE", "Deployment")
	NewCollector(15)
	// Match production default (chart log_level: info): the eager
	// fmt.Sprintf cost in debug logs is still paid at info level, but
	// the lines are not emitted or written to stderr.
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
}
