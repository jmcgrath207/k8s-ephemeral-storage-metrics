package pod

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog/log"
)

var (
	podGaugeVec                        *prometheus.GaugeVec
	containerVolumeUsageVec            *prometheus.GaugeVec
	containerPercentageLimitsVec       *prometheus.GaugeVec
	containerPercentageVolumeLimitsVec *prometheus.GaugeVec
	containerRootfsUsedBytesVec        *prometheus.GaugeVec
	containerRootfsAvailableBytesVec   *prometheus.GaugeVec
	containerRootfsCapacityBytesVec    *prometheus.GaugeVec
	containerLogsUsedBytesVec          *prometheus.GaugeVec
	containerLogsAvailableBytesVec     *prometheus.GaugeVec
	containerLogsCapacityBytesVec      *prometheus.GaugeVec
	containerRootfsUsagePercentageVec  *prometheus.GaugeVec
	containerLogsUsagePercentageVec    *prometheus.GaugeVec
	containerRootfsInodesVec           *prometheus.GaugeVec
	containerRootfsInodesFreeVec       *prometheus.GaugeVec
	containerRootfsInodesUsedVec       *prometheus.GaugeVec
	containerLogsInodesVec             *prometheus.GaugeVec
	containerLogsInodesFreeVec         *prometheus.GaugeVec
	containerLogsInodesUsedVec         *prometheus.GaugeVec
	inodesGaugeVec                     *prometheus.GaugeVec
	inodesFreeGaugeVec                 *prometheus.GaugeVec
	inodesUsedGaugeVec                 *prometheus.GaugeVec

	// nodeTrackers holds per-node scrape-driven eviction state.
	// Keyed by nodeName; value is *podTracker.
	nodeTrackers sync.Map

	// scrapeMissTolerance is the number of consecutive scrapes a pod
	// can be missing from the stats summary before its metrics are evicted.
	// Set in NewCollector from the SCRAPE_MISS_TOLERANCE env var.
	scrapeMissTolerance int
)

// podTracker tracks which pods were seen on a node across scrapes.
// On each scrape, pods present in the stats summary reset their miss count
// to 0. Pods absent from the stats summary increment their miss count; when
// it reaches scrapeMissTolerance, the pod's metrics are evicted.
type podTracker struct {
	mu       sync.Mutex
	lastSeen map[string]int
}

func podKey(namespace, name string) string {
	return namespace + "/" + name
}

func splitPodKey(key string) (namespace, name string) {
	namespace, name, ok := strings.Cut(key, "/")
	if !ok {
		return "", key
	}
	return namespace, name
}

// The kubelet reports these stats as uint64. ClampedInt64 keeps a value above
// math.MaxInt64 (an NFS volume reports 2^63 bytes of capacity) from failing the
// decode of the whole node summary.
type FsStats struct {
	AvailableBytes ClampedInt64 `json:"availableBytes"`
	CapacityBytes  ClampedInt64 `json:"capacityBytes"`
	UsedBytes      ClampedInt64 `json:"usedBytes"`
	Inodes         ClampedInt64 `json:"inodes"`
	InodesFree     ClampedInt64 `json:"inodesFree"`
	InodesUsed     ClampedInt64 `json:"inodesUsed"`
}

type Volume struct {
	AvailableBytes ClampedInt64 `json:"availableBytes"`
	CapacityBytes  ClampedInt64 `json:"capacityBytes"`
	UsedBytes      ClampedInt64 `json:"usedBytes"`
	Name           string       `json:"name"`
}

type ContainerStats struct {
	Name   string  `json:"name"`
	Rootfs FsStats `json:"rootfs"`
	Logs   FsStats `json:"logs"`
}

func (cr Collector) createMetrics() {

	podGaugeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_pod_usage",
		Help: "Current ephemeral byte usage of pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
		},
	)

	prometheus.MustRegister(podGaugeVec)

	containerVolumeUsageVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_volume_usage",
		Help: "Current ephemeral storage used by a container's volume in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
			// Name of Volume
			"volume_name",
			// Name of Mount Path
			"mount_path",
		},
	)

	prometheus.MustRegister(containerVolumeUsageVec)

	containerPercentageLimitsVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_limit_percentage",
		Help: "Percentage of ephemeral storage used by a container in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
			// Source of the limit (either "container" for pod.spec.containers.resources.limits or "node")
			"source",
		},
	)

	prometheus.MustRegister(containerPercentageLimitsVec)

	containerPercentageVolumeLimitsVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_volume_limit_percentage",
		Help: "Percentage of ephemeral storage used by a container's volume in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
			// Name of Volume
			"volume_name",
			// Name of Mount Path
			"mount_path",
		},
	)

	prometheus.MustRegister(containerPercentageVolumeLimitsVec)

	containerRootfsUsedBytesVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_rootfs_used_bytes",
		Help: "Current rootfs bytes used by a container in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
		},
	)
	prometheus.MustRegister(containerRootfsUsedBytesVec)

	containerRootfsAvailableBytesVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_rootfs_available_bytes",
		Help: "Current rootfs bytes available to a container in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
		},
	)
	prometheus.MustRegister(containerRootfsAvailableBytesVec)

	containerRootfsCapacityBytesVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_rootfs_capacity_bytes",
		Help: "Current rootfs bytes capacity for a container in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
		},
	)
	prometheus.MustRegister(containerRootfsCapacityBytesVec)

	containerLogsUsedBytesVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_logs_used_bytes",
		Help: "Current logs bytes used by a container in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
		},
	)
	prometheus.MustRegister(containerLogsUsedBytesVec)

	containerLogsAvailableBytesVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_logs_available_bytes",
		Help: "Current logs bytes available to a container in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
		},
	)
	prometheus.MustRegister(containerLogsAvailableBytesVec)

	containerLogsCapacityBytesVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_logs_capacity_bytes",
		Help: "Current logs bytes capacity for a container in a pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
			// Name of container
			"container",
		},
	)
	prometheus.MustRegister(containerLogsCapacityBytesVec)

	containerRootfsUsagePercentageVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_rootfs_usage_percentage",
		Help: "Percentage of rootfs capacity used by a container in a pod",
	},
		[]string{
			"pod_name",
			"pod_namespace",
			"node_name",
			"container",
		},
	)
	prometheus.MustRegister(containerRootfsUsagePercentageVec)

	containerLogsUsagePercentageVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_logs_usage_percentage",
		Help: "Percentage of logs capacity used by a container in a pod",
	},
		[]string{
			"pod_name",
			"pod_namespace",
			"node_name",
			"container",
		},
	)
	prometheus.MustRegister(containerLogsUsagePercentageVec)

	containerRootfsInodesVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_rootfs_inodes",
		Help: "Maximum number of inodes in the container rootfs",
	},
		[]string{
			"pod_name",
			"pod_namespace",
			"node_name",
			"container",
		},
	)
	prometheus.MustRegister(containerRootfsInodesVec)

	containerRootfsInodesFreeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_rootfs_inodes_free",
		Help: "Number of free inodes in the container rootfs",
	},
		[]string{
			"pod_name",
			"pod_namespace",
			"node_name",
			"container",
		},
	)
	prometheus.MustRegister(containerRootfsInodesFreeVec)

	containerRootfsInodesUsedVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_rootfs_inodes_used",
		Help: "Number of used inodes in the container rootfs",
	},
		[]string{
			"pod_name",
			"pod_namespace",
			"node_name",
			"container",
		},
	)
	prometheus.MustRegister(containerRootfsInodesUsedVec)

	containerLogsInodesVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_logs_inodes",
		Help: "Maximum number of inodes in the container logs",
	},
		[]string{
			"pod_name",
			"pod_namespace",
			"node_name",
			"container",
		},
	)
	prometheus.MustRegister(containerLogsInodesVec)

	containerLogsInodesFreeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_logs_inodes_free",
		Help: "Number of free inodes in the container logs",
	},
		[]string{
			"pod_name",
			"pod_namespace",
			"node_name",
			"container",
		},
	)
	prometheus.MustRegister(containerLogsInodesFreeVec)

	containerLogsInodesUsedVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_container_logs_inodes_used",
		Help: "Number of used inodes in the container logs",
	},
		[]string{
			"pod_name",
			"pod_namespace",
			"node_name",
			"container",
		},
	)
	prometheus.MustRegister(containerLogsInodesUsedVec)

	inodesGaugeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_inodes",
		Help: "Maximum number of inodes in the pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
		},
	)

	prometheus.MustRegister(inodesGaugeVec)

	inodesFreeGaugeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_inodes_free",
		Help: "Number of free inodes in the pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
		},
	)

	prometheus.MustRegister(inodesFreeGaugeVec)

	inodesUsedGaugeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_inodes_used",
		Help: "Number of used inodes in the pod",
	},
		[]string{
			// name of pod for Ephemeral Storage
			"pod_name",
			// namespace of pod for Ephemeral Storage
			"pod_namespace",
			// Name of Node where pod is placed.
			"node_name",
		},
	)

	prometheus.MustRegister(inodesUsedGaugeVec)
}

func (cr Collector) SetMetrics(podName string, podNamespace string, nodeName string, usedBytes float64, availableBytes float64, capacityBytes float64, inodes float64, inodesFree float64, inodesUsed float64, volumes []Volume, containers []ContainerStats) {

	var setValue float64
	cr.lookupMutex.RLock()
	podResult, okPodResult := (*cr.lookup)[podKey(podNamespace, podName)]
	cr.lookupMutex.RUnlock()

	// Index the reported volumes by name once so the per-container volume
	// matching below is a map lookup instead of a linear scan.
	var volumesByName map[string]Volume
	if (cr.containerVolumeUsage || cr.containerVolumeLimitsPercentage) && len(volumes) > 0 {
		volumesByName = make(map[string]Volume, len(volumes))
		for _, v := range volumes {
			volumesByName[v.Name] = v
		}
	}

	// TODO: something seems wrong about the metrics.
	//		the volume capacityBytes is not reflected in this query
	// 		kubectl get --raw "/api/v1/nodes/ephemeral-metrics-cluster-worker/proxy/stats/summary"
	// 		need to source it from the pod spec
	// 		make issue upstream with CA advisor
	if cr.containerVolumeUsage {
		if okPodResult {
			for _, c := range podResult.containers {
				if c.emptyDirVolumes != nil {
					for _, edv := range c.emptyDirVolumes {
						if v, ok := volumesByName[edv.name]; ok {
							// Label order matches the vec: pod_name, pod_namespace,
							// node_name, container, volume_name, mount_path.
							containerVolumeUsageVec.WithLabelValues(podName, podNamespace, nodeName, c.name, v.Name, edv.mountPath).
								Set(float64(v.UsedBytes))
						}
					}
				}
			}
		}
	}

	if cr.containerVolumeLimitsPercentage {
		if okPodResult {
			for _, c := range podResult.containers {
				if c.emptyDirVolumes != nil {
					for _, edv := range c.emptyDirVolumes {
						if edv.sizeLimit != 0 {
							if v, ok := volumesByName[edv.name]; ok {
								// Both are bytes: the kubelet reports usedBytes, and the size limit is a
								// resource.Quantity read with AsApproximateFloat64. The value may pass 100
								// for a volume over its limit.
								setValue = float64(v.UsedBytes) / edv.sizeLimit * 100.0
								containerPercentageVolumeLimitsVec.WithLabelValues(podName, podNamespace, nodeName, c.name, v.Name, edv.mountPath).
									Set(setValue)
							}
						}
					}
				}
			}
		}
	}

	if cr.containerLimitsPercentage {
		if okPodResult {
			for _, c := range podResult.containers {
				// Label order matches the vec: pod_name, pod_namespace,
				// node_name, container, source.
				source := "node"
				if c.limit != 0 {
					// Use limit if found. Both are bytes, as above.
					source = "container"
					setValue = usedBytes / c.limit * 100.0
				} else if capacityBytes > 0. {
					// Default to Node Used Ephemeral Storage
					setValue = math.Max(capacityBytes-availableBytes, 0.) * 100.0 / capacityBytes
				} else {
					setValue = math.NaN()
				}
				containerPercentageLimitsVec.WithLabelValues(podName, podNamespace, nodeName, c.name, source).Set(setValue)
			}
		}
	}

	if cr.containerRootfsUsage {
		for _, c := range containers {
			// Label order matches the vec: pod_name, pod_namespace,
			// node_name, container.
			containerRootfsUsedBytesVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Rootfs.UsedBytes))
			containerRootfsAvailableBytesVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Rootfs.AvailableBytes))
			containerRootfsCapacityBytesVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Rootfs.CapacityBytes))
			if c.Rootfs.CapacityBytes > 0 {
				containerRootfsUsagePercentageVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Rootfs.UsedBytes) / float64(c.Rootfs.CapacityBytes) * 100.0)
			}
			if cr.inodes {
				containerRootfsInodesVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Rootfs.Inodes))
				containerRootfsInodesFreeVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Rootfs.InodesFree))
				containerRootfsInodesUsedVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Rootfs.InodesUsed))
			}
		}
	}

	if cr.containerLogsUsage {
		for _, c := range containers {
			containerLogsUsedBytesVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Logs.UsedBytes))
			containerLogsAvailableBytesVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Logs.AvailableBytes))
			containerLogsCapacityBytesVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Logs.CapacityBytes))
			if c.Logs.CapacityBytes > 0 {
				containerLogsUsagePercentageVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Logs.UsedBytes) / float64(c.Logs.CapacityBytes) * 100.0)
			}
			if cr.inodes {
				containerLogsInodesVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Logs.Inodes))
				containerLogsInodesFreeVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Logs.InodesFree))
				containerLogsInodesUsedVec.WithLabelValues(podName, podNamespace, nodeName, c.Name).Set(float64(c.Logs.InodesUsed))
			}
		}
	}

	if cr.podUsage {
		podGaugeVec.WithLabelValues(podName, podNamespace, nodeName).Set(usedBytes)
	}

	if cr.inodes {
		inodesGaugeVec.WithLabelValues(podName, podNamespace, nodeName).Set(inodes)
		inodesFreeGaugeVec.WithLabelValues(podName, podNamespace, nodeName).Set(inodesFree)
		inodesUsedGaugeVec.WithLabelValues(podName, podNamespace, nodeName).Set(inodesUsed)
	}
}

// evictPodByName evicts exporter metrics by pod and container name. It
// reads only p.Name and p.Namespace from the podView contract; if you add
// a read of another field, add it to podView and toPodView first.
func evictPodByName(p podView) {
	start := time.Now()
	match := prometheus.Labels{"pod_name": p.Name, "pod_namespace": p.Namespace}
	podGaugeVec.DeletePartialMatch(match)
	inodesGaugeVec.DeletePartialMatch(match)
	inodesFreeGaugeVec.DeletePartialMatch(match)
	inodesUsedGaugeVec.DeletePartialMatch(match)
	containerRootfsUsedBytesVec.DeletePartialMatch(match)
	containerRootfsAvailableBytesVec.DeletePartialMatch(match)
	containerRootfsCapacityBytesVec.DeletePartialMatch(match)
	containerLogsUsedBytesVec.DeletePartialMatch(match)
	containerLogsAvailableBytesVec.DeletePartialMatch(match)
	containerLogsCapacityBytesVec.DeletePartialMatch(match)
	containerRootfsUsagePercentageVec.DeletePartialMatch(match)
	containerLogsUsagePercentageVec.DeletePartialMatch(match)
	containerRootfsInodesVec.DeletePartialMatch(match)
	containerRootfsInodesFreeVec.DeletePartialMatch(match)
	containerRootfsInodesUsedVec.DeletePartialMatch(match)
	containerLogsInodesVec.DeletePartialMatch(match)
	containerLogsInodesFreeVec.DeletePartialMatch(match)
	containerLogsInodesUsedVec.DeletePartialMatch(match)
	containerVolumeUsageVec.DeletePartialMatch(match)
	containerPercentageLimitsVec.DeletePartialMatch(match)
	containerPercentageVolumeLimitsVec.DeletePartialMatch(match)
	duration := time.Since(start)
	if duration > 100*time.Millisecond {
		log.Warn().
			Str("pod", fmt.Sprintf("%s/%s", p.Namespace, p.Name)).
			Dur("duration", duration).
			Msg("Pod metrics eviction took longer than 100ms")
	}
}

// EvictPodByNode Evicts exporter metrics by Node
func EvictPodByNode(deleteLabel *prometheus.Labels) {
	if nodeName, ok := (*deleteLabel)["node_name"]; ok {
		nodeTrackers.Delete(nodeName)
	}
	podGaugeVec.DeletePartialMatch(*deleteLabel)
	containerVolumeUsageVec.DeletePartialMatch(*deleteLabel)
	containerPercentageLimitsVec.DeletePartialMatch(*deleteLabel)
	containerPercentageVolumeLimitsVec.DeletePartialMatch(*deleteLabel)
	containerRootfsUsedBytesVec.DeletePartialMatch(*deleteLabel)
	containerRootfsAvailableBytesVec.DeletePartialMatch(*deleteLabel)
	containerRootfsCapacityBytesVec.DeletePartialMatch(*deleteLabel)
	containerLogsUsedBytesVec.DeletePartialMatch(*deleteLabel)
	containerLogsAvailableBytesVec.DeletePartialMatch(*deleteLabel)
	containerLogsCapacityBytesVec.DeletePartialMatch(*deleteLabel)
	containerRootfsUsagePercentageVec.DeletePartialMatch(*deleteLabel)
	containerLogsUsagePercentageVec.DeletePartialMatch(*deleteLabel)
	containerRootfsInodesVec.DeletePartialMatch(*deleteLabel)
	containerRootfsInodesFreeVec.DeletePartialMatch(*deleteLabel)
	containerRootfsInodesUsedVec.DeletePartialMatch(*deleteLabel)
	containerLogsInodesVec.DeletePartialMatch(*deleteLabel)
	containerLogsInodesFreeVec.DeletePartialMatch(*deleteLabel)
	containerLogsInodesUsedVec.DeletePartialMatch(*deleteLabel)
	inodesGaugeVec.DeletePartialMatch(*deleteLabel)
	inodesFreeGaugeVec.DeletePartialMatch(*deleteLabel)
	inodesUsedGaugeVec.DeletePartialMatch(*deleteLabel)
}

// EvictStalePods evicts metrics for pods on nodeName that have been absent
// from the kubelet stats summary for scrapeMissTolerance consecutive scrapes.
//
// Each scrape passes the current set of namespace/name keys from the stats
// summary; EvictStalePods constructs a minimal podView{Name, Namespace} for
// eviction, which is all evictPodByName reads.
//
// Query failures (node unreachable) do not call this function — the caller
// returns early on error, so miss counts are not incremented spuriously.
func EvictStalePods(nodeName string, currentPods []string) {
	t, _ := nodeTrackers.LoadOrStore(nodeName, &podTracker{lastSeen: make(map[string]int)})
	tracker := t.(*podTracker)

	tracker.mu.Lock()
	defer tracker.mu.Unlock()

	currentSet := make(map[string]struct{}, len(currentPods))
	for _, key := range currentPods {
		currentSet[key] = struct{}{}
		tracker.lastSeen[key] = 0
	}

	for key, misses := range tracker.lastSeen {
		if _, exists := currentSet[key]; !exists {
			misses++
			if misses >= scrapeMissTolerance {
				ns, name := splitPodKey(key)
				log.Info().Msgf("Scrape-driven eviction: pod %s/%s on node %s missing %d scrapes, evicting", ns, name, nodeName, misses)
				evictPodByName(podView{Name: name, Namespace: ns})
				delete(tracker.lastSeen, key)
			} else {
				tracker.lastSeen[key] = misses
			}
		}
	}
}
