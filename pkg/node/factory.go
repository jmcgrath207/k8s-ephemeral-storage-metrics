package node

import (
	"fmt"
	"os"
	"strconv"
	"sync"

	mapset "github.com/deckarep/golang-set/v2"
	"github.com/rs/zerolog/log"

	"github.com/jmcgrath207/k8s-ephemeral-storage-metrics/pkg/dev"
)

var (
	waitGroup sync.WaitGroup
)

type Node struct {
	AdjustedPollingRate     bool
	deployType              string
	MaxNodeQueryConcurrency int
	nodeAvailable           bool
	nodeCapacity            bool
	nodePercentage          bool
	sampleInterval          int64
	scrapeFromKubelet       bool
	kubeletReadOnlyPort     int
	nodeLabelSelector       string
	Set                     mapset.Set[string]
	KubeletEndpoint         *sync.Map // key=nodeName val=kubeletEndpoint
	WaitGroup               *sync.WaitGroup
	queryMissTolerance      int
	queryMisses             *queryMissCounter
}

func NewCollector(sampleInterval int64) Node {

	adjustedPollingRate, _ := strconv.ParseBool(dev.GetEnv("ADJUSTED_POLLING_RATE", "false"))
	deployType := dev.GetEnv("DEPLOY_TYPE", "DaemonSet")
	nodeAvailable, _ := strconv.ParseBool(dev.GetEnv("EPHEMERAL_STORAGE_NODE_AVAILABLE", "false"))
	nodeCapacity, _ := strconv.ParseBool(dev.GetEnv("EPHEMERAL_STORAGE_NODE_CAPACITY", "false"))
	nodePercentage, _ := strconv.ParseBool(dev.GetEnv("EPHEMERAL_STORAGE_NODE_PERCENTAGE", "false"))
	maxNodeQueryConcurrency, _ := strconv.Atoi(dev.GetEnv("MAX_NODE_CONCURRENCY", "10"))
	scrapeFromKubelet, _ := strconv.ParseBool(dev.GetEnv("SCRAPE_FROM_KUBELET", "false"))
	kubeletReadOnlyPort, _ := strconv.Atoi(dev.GetEnv("KUBELET_READONLY_PORT", "0"))
	nodeLabelSelector := dev.GetEnv("NODE_LABEL_SELECTOR", "")
	queryMissTolerance, _ := strconv.Atoi(dev.GetEnv("SCRAPE_MISS_TOLERANCE", "2"))
	if queryMissTolerance < 1 {
		queryMissTolerance = 2
	}
	set := mapset.NewSet[string]()
	mp := &sync.Map{}

	if deployType != "Deployment" && deployType != "DaemonSet" {
		log.Error().Msg(fmt.Sprintf("deployType must be 'Deployment' or 'DaemonSet', got %s", deployType))
		os.Exit(1)
	}

	node := Node{
		AdjustedPollingRate:     adjustedPollingRate,
		deployType:              deployType,
		MaxNodeQueryConcurrency: maxNodeQueryConcurrency,
		nodeAvailable:           nodeAvailable,
		nodeCapacity:            nodeCapacity,
		nodePercentage:          nodePercentage,
		sampleInterval:          sampleInterval,
		scrapeFromKubelet:       scrapeFromKubelet,
		kubeletReadOnlyPort:     kubeletReadOnlyPort,
		nodeLabelSelector:       nodeLabelSelector,
		Set:                     set,
		KubeletEndpoint:         mp,
		WaitGroup:               &waitGroup,
		queryMissTolerance:      queryMissTolerance,
		queryMisses:             newQueryMissCounter(),
	}
	node.createMetrics()

	if node.deployType != "Deployment" {
		node.Set.Add(dev.GetEnv("CURRENT_NODE_NAME", ""))
	}

	return node
}

// watchStarter is the function StartWatch uses to begin watching. It is a
// package variable so tests can substitute a lightweight stand-in and
// observe exactly when watching begins, instead of driving a real informer
// against a Kubernetes API server.
var watchStarter = func(n *Node) { n.Watch() }

// SetWatchStarter overrides the function StartWatch uses to begin watching
// and returns a func that restores the previous behavior. It exists so
// tests can observe StartWatch invocations deterministically without
// running a real informer.
func SetWatchStarter(f func(n *Node)) (restore func()) {
	prev := watchStarter
	watchStarter = f
	return func() { watchStarter = prev }
}

// StartWatch starts the node informer in Deployment mode after dependent
// metrics are initialized.
func (n *Node) StartWatch() {
	if n.deployType == "Deployment" {
		go watchStarter(n)
	}
}
