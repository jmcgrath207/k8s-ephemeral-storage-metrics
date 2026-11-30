package node

import (
	"fmt"
	"math"
	"sync"

	"github.com/jmcgrath207/k8s-ephemeral-storage-metrics/pkg/pod"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/rs/zerolog/log"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

var (
	AdjustedPollingRateGaugeVec *prometheus.GaugeVec
	nodeAvailableGaugeVec       *prometheus.GaugeVec
	nodeCapacityGaugeVec        *prometheus.GaugeVec
	nodePercentageGaugeVec      *prometheus.GaugeVec
)

func (n *Node) createMetrics() {

	nodeAvailableGaugeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_node_available",
		Help: "Available ephemeral storage for a node",
	},
		[]string{
			// Name of Node where pod is placed.
			"node_name",
		},
	)

	prometheus.MustRegister(nodeAvailableGaugeVec)

	nodeCapacityGaugeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_node_capacity",
		Help: "Capacity of ephemeral storage for a node",
	},
		[]string{
			// Name of Node where pod is placed.
			"node_name",
		},
	)

	prometheus.MustRegister(nodeCapacityGaugeVec)

	nodePercentageGaugeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "ephemeral_storage_node_percentage",
		Help: "Percentage of ephemeral storage used on a node",
	},
		[]string{
			// Name of Node where pod is placed.
			"node_name",
		},
	)

	prometheus.MustRegister(nodePercentageGaugeVec)

	if n.AdjustedPollingRate {
		AdjustedPollingRateGaugeVec = prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "ephemeral_storage_adjusted_polling_rate",
			Help: "AdjustTime polling rate time after a Node API queries in Milliseconds",
		},
			[]string{
				// Name of Node where pod is placed.
				"node_name",
			})

		prometheus.MustRegister(AdjustedPollingRateGaugeVec)
	}

}

func (n *Node) SetMetrics(nodeName string, availableBytes float64, capacityBytes float64) {

	if n.nodeAvailable {
		nodeAvailableGaugeVec.With(prometheus.Labels{"node_name": nodeName}).Set(availableBytes)
		log.Debug().Msg(fmt.Sprintf("Node: %s available bytes: %f", nodeName, availableBytes))
	}

	if n.nodeCapacity {
		nodeCapacityGaugeVec.With(prometheus.Labels{"node_name": nodeName}).Set(capacityBytes)
		log.Debug().Msg(fmt.Sprintf("Node: %s capacity bytes: %f", nodeName, capacityBytes))
	}

	if n.nodePercentage {
		setValue := math.NaN()
		if capacityBytes > 0. {
			setValue = math.Max(capacityBytes-availableBytes, 0.) * 100.0 / capacityBytes
		}
		nodePercentageGaugeVec.With(prometheus.Labels{"node_name": nodeName}).Set(setValue)
		log.Debug().Msg(fmt.Sprintf("Node: %s percentage used: %f", nodeName, setValue))
	}

}

func (n *Node) evict(node string) {
	n.Set.Remove(node)
	if n.queryMisses != nil {
		n.queryMisses.reset(node)
	}
	n.dropMetrics(node)
	log.Info().Msgf("Node %s does not exist or is unresponsive. Removed from monitoring", node)
}

func (n *Node) dropMetrics(node string) {
	deleteLabel := prometheus.Labels{"node_name": node}

	nodeAvailableGaugeVec.DeletePartialMatch(deleteLabel)
	nodeCapacityGaugeVec.DeletePartialMatch(deleteLabel)
	nodePercentageGaugeVec.DeletePartialMatch(deleteLabel)
	if n.AdjustedPollingRate {
		AdjustedPollingRateGaugeVec.DeletePartialMatch(deleteLabel)
	}
	pod.EvictPodByNode(&deleteLabel)
}

type queryMissCounter struct {
	mu     sync.Mutex
	misses map[string]int
}

func newQueryMissCounter() *queryMissCounter {
	return &queryMissCounter{misses: make(map[string]int)}
}

func (c *queryMissCounter) inc(node string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.misses[node]++
	return c.misses[node]
}

func (c *queryMissCounter) reset(node string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.misses, node)
}

// queryFailed evicts on NotFound, and otherwise only after queryMissTolerance
// consecutive failures. A DaemonSet runs no node informer to add its node back,
// so it drops the node's series but keeps querying it.
func (n *Node) queryFailed(node string, err error) {
	if apierrors.IsNotFound(err) {
		n.evict(node)
		return
	}
	misses := n.queryMisses.inc(node)
	if misses < n.queryMissTolerance {
		log.Warn().Msgf("Node %s: stats query failed (%d/%d), keeping its metrics: %v", node, misses, n.queryMissTolerance, err)
		return
	}
	if n.deployType == "Deployment" {
		n.evict(node)
		return
	}
	n.queryMisses.reset(node)
	n.dropMetrics(node)
	log.Info().Msgf("Node %s: stats query failed %d times in a row. Dropped its metrics until the next successful query", node, misses)
}
