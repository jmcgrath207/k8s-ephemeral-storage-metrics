package node

import (
	"errors"
	"math"
	"os"
	"sync"
	"testing"
	"time"

	mapset "github.com/deckarep/golang-set/v2"
	dto "github.com/prometheus/client_model/go"

	"github.com/jmcgrath207/k8s-ephemeral-storage-metrics/pkg/pod"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

var podOnce sync.Once

// initPodGauges registers pod-level gauge vecs so node tests that
// call pod.EvictPodByNode (from Node.evict) don't panic on nil gauges.
func initPodGauges() {
	podOnce.Do(func() {
		defer func() { recover() }()
		// Avoid os.Exit(1) from pod.NewCollector guard
		// that requires DEPLOY_TYPE=Deployment when CURRENT_NODE_NAME empty.
		os.Setenv("DEPLOY_TYPE", "Deployment")
		pod.NewCollector(15)
	})
}

func getGaugeValue(t *testing.T, gv *prometheus.GaugeVec, labels prometheus.Labels) float64 {
	t.Helper()
	m, err := gv.GetMetricWith(labels)
	if err != nil {
		t.Fatalf("GetMetricWith(%v): %v", labels, err)
	}
	var metric dto.Metric
	if err := m.Write(&metric); err != nil {
		t.Fatalf("Write: %v", err)
	}
	return metric.GetGauge().GetValue()
}

func TestNode(t *testing.T) {
	// createMetrics registers node gauge vecs globally;
	// Must run exactly once per test binary.
	n := &Node{
		AdjustedPollingRate:     true,
		deployType:              "Deployment",
		sampleInterval:          15,
		nodeAvailable:           true,
		nodeCapacity:            true,
		nodePercentage:          true,
		MaxNodeQueryConcurrency: 10,
		Set:                     mapset.NewSet[string](),
		KubeletEndpoint:         &sync.Map{},
		WaitGroup:               &sync.WaitGroup{},
	}
	n.createMetrics()

	t.Run("getKubeletEndpoint_internalIP", func(t *testing.T) {
		n1 := &Node{kubeletReadOnlyPort: 0}
		node := &v1.Node{
			Status: v1.NodeStatus{
				Addresses: []v1.NodeAddress{
					{Type: v1.NodeInternalIP, Address: "10.0.0.1"},
				},
				DaemonEndpoints: v1.NodeDaemonEndpoints{
					KubeletEndpoint: v1.DaemonEndpoint{Port: 10250},
				},
			},
		}
		ep := n1.getKubeletEndpoint(node)
		want := "https://10.0.0.1:10250"
		if ep != want {
			t.Errorf("got %q, want %q", ep, want)
		}
	})

	t.Run("getKubeletEndpoint_readOnlyPort", func(t *testing.T) {
		n2 := &Node{kubeletReadOnlyPort: 10255}
		node := &v1.Node{
			Status: v1.NodeStatus{
				Addresses: []v1.NodeAddress{
					{Type: v1.NodeInternalIP, Address: "10.0.0.1"},
				},
				DaemonEndpoints: v1.NodeDaemonEndpoints{
					KubeletEndpoint: v1.DaemonEndpoint{Port: 10250},
				},
			},
		}
		ep := n2.getKubeletEndpoint(node)
		want := "http://10.0.0.1:10255"
		if ep != want {
			t.Errorf("got %q, want %q", ep, want)
		}
	})

	t.Run("getKubeletEndpoint_noInternalIP", func(t *testing.T) {
		n3 := &Node{}
		nodeNoIP := &v1.Node{
			Status: v1.NodeStatus{
				Addresses: []v1.NodeAddress{
					{Type: v1.NodeExternalIP, Address: "1.2.3.4"},
				},
				DaemonEndpoints: v1.NodeDaemonEndpoints{
					KubeletEndpoint: v1.DaemonEndpoint{Port: 10250},
				},
			},
		}
		ep := n3.getKubeletEndpoint(nodeNoIP)
		if ep != "" {
			t.Errorf("expected empty, got %q", ep)
		}
	})

	t.Run("checkKubeletStatus", func(t *testing.T) {
		t.Run("ready", func(t *testing.T) {
			conditions := []v1.NodeCondition{{Reason: "KubeletReady"}}
			if !checkKubeletStatus(&conditions) {
				t.Error("expected true for KubeletReady")
			}
		})
		t.Run("notReady", func(t *testing.T) {
			conditions := []v1.NodeCondition{{Reason: "KubeletNotReady"}}
			if checkKubeletStatus(&conditions) {
				t.Error("expected false for non-KubeletReady")
			}
		})
		t.Run("empty", func(t *testing.T) {
			conditions := []v1.NodeCondition{}
			if checkKubeletStatus(&conditions) {
				t.Error("expected false for empty conditions")
			}
		})
	})

	t.Run("SetMetrics", func(t *testing.T) {
		n.SetMetrics("set-node", 5000, 10000)

		v := getGaugeValue(t, nodeAvailableGaugeVec, prometheus.Labels{"node_name": "set-node"})
		if v != 5000 {
			t.Errorf("available: got %f, want 5000", v)
		}

		v = getGaugeValue(t, nodeCapacityGaugeVec, prometheus.Labels{"node_name": "set-node"})
		if v != 10000 {
			t.Errorf("capacity: got %f, want 10000", v)
		}

		v = getGaugeValue(t, nodePercentageGaugeVec, prometheus.Labels{"node_name": "set-node"})
		if v != 50 {
			t.Errorf("percentage: got %f, want 50", v)
		}

		n.SetMetrics("zero-cap-node", 0, 0)
		v = getGaugeValue(t, nodePercentageGaugeVec, prometheus.Labels{"node_name": "zero-cap-node"})
		if !math.IsNaN(v) {
			t.Errorf("expected NaN for zero capacity, got %f", v)
		}

		// Set full usage: available=0, capacity=10000 → 100%
		n.SetMetrics("full-node", 0, 10000)
		v = getGaugeValue(t, nodePercentageGaugeVec, prometheus.Labels{"node_name": "full-node"})
		if v != 100 {
			t.Errorf("full usage: got %f, want 100", v)
		}
	})

	t.Run("SetMetrics_disabled_no_panic", func(t *testing.T) {
		nDisabled := &Node{}
		nDisabled.SetMetrics("disabled-node", 1000, 5000)
	})

	t.Run("createMetrics_AdjustedPollingRate_registered", func(t *testing.T) {
		if AdjustedPollingRateGaugeVec == nil {
			t.Error("AdjustedPollingRateGaugeVec should be non-nil after createMetrics with true")
		}
		count := testutil.CollectAndCount(AdjustedPollingRateGaugeVec)
		if count < 0 {
			t.Error("unexpected negative count")
		}
	})

	t.Run("evict", func(t *testing.T) {
		initPodGauges()

		nEvict := &Node{
			AdjustedPollingRate: true,
			deployType:          "Deployment",
			Set:                 mapset.NewSet[string](),
			KubeletEndpoint:     &sync.Map{},
			WaitGroup:           &sync.WaitGroup{},
		}
		nEvict.Set.Add("evict-node")
		nEvict.Set.Add("keep-node")

		// Set metrics to verify cleanup
		nEvict.SetMetrics("evict-node", 1000, 5000)

		nEvict.evict("evict-node")

		if nEvict.Set.Contains("evict-node") {
			t.Error("evict-node should be removed from Set")
		}
		if !nEvict.Set.Contains("keep-node") {
			t.Error("keep-node should still be in Set")
		}
	})

	t.Run("queryFailed", func(t *testing.T) {
		initPodGauges()

		transient := errors.New("the server is currently unable to handle the request")
		notFound := apierrors.NewNotFound(v1.Resource("nodes"), "gone-node")

		newNode := func(deployType string) *Node {
			return &Node{
				deployType:         deployType,
				nodeAvailable:      true,
				Set:                mapset.NewSet[string](),
				KubeletEndpoint:    &sync.Map{},
				WaitGroup:          &sync.WaitGroup{},
				queryMissTolerance: 2,
				queryMisses:        newQueryMissCounter(),
			}
		}

		t.Run("transient_below_tolerance_keeps_node", func(t *testing.T) {
			nq := newNode("Deployment")
			nq.Set.Add("blip-node")
			nq.SetMetrics("blip-node", 1000, 5000)
			if !hasNodeSeries(t, "blip-node") {
				t.Fatal("precondition: blip-node should have series")
			}

			nq.queryFailed("blip-node", transient)

			if !nq.Set.Contains("blip-node") {
				t.Fatal("one transient failure should not evict the node")
			}
			if !hasNodeSeries(t, "blip-node") {
				t.Fatal("one transient failure should keep the node's series")
			}
		})

		t.Run("success_resets_misses", func(t *testing.T) {
			nq := newNode("Deployment")
			nq.Set.Add("flaky-node")

			nq.queryFailed("flaky-node", transient)
			nq.queryMisses.reset("flaky-node")
			nq.queryFailed("flaky-node", transient)

			if !nq.Set.Contains("flaky-node") {
				t.Fatal("failures separated by a success are not consecutive and should not evict")
			}
		})

		t.Run("deployment_evicts_at_tolerance", func(t *testing.T) {
			nq := newNode("Deployment")
			nq.Set.Add("down-node")
			nq.SetMetrics("down-node", 1000, 5000)
			if !hasNodeSeries(t, "down-node") {
				t.Fatal("precondition: down-node should have series")
			}

			nq.queryFailed("down-node", transient)
			nq.queryFailed("down-node", transient)

			if nq.Set.Contains("down-node") {
				t.Fatal("Deployment should evict after queryMissTolerance consecutive failures")
			}
			if hasNodeSeries(t, "down-node") {
				t.Fatal("evicted node should have no series")
			}
		})

		t.Run("daemonset_drops_series_keeps_node", func(t *testing.T) {
			nq := newNode("DaemonSet")
			nq.Set.Add("local-node")
			nq.SetMetrics("local-node", 1000, 5000)
			if !hasNodeSeries(t, "local-node") {
				t.Fatal("precondition: local-node should have series")
			}

			nq.queryFailed("local-node", transient)
			nq.queryFailed("local-node", transient)

			if !nq.Set.Contains("local-node") {
				t.Fatal("DaemonSet has no node informer to re-add its node, so it must stay in Set")
			}
			if hasNodeSeries(t, "local-node") {
				t.Fatal("DaemonSet should drop stale series after queryMissTolerance failures")
			}
		})

		t.Run("not_found_evicts_immediately", func(t *testing.T) {
			nq := newNode("Deployment")
			nq.Set.Add("gone-node")
			nq.SetMetrics("gone-node", 1000, 5000)
			if !hasNodeSeries(t, "gone-node") {
				t.Fatal("precondition: gone-node should have series")
			}

			nq.queryFailed("gone-node", notFound)

			if nq.Set.Contains("gone-node") {
				t.Fatal("NotFound should evict without waiting for the tolerance")
			}
			if hasNodeSeries(t, "gone-node") {
				t.Fatal("NotFound should drop the node's series")
			}
		})
	})
}

func hasNodeSeries(t *testing.T, node string) bool {
	t.Helper()
	ch := make(chan prometheus.Metric, 16)
	nodeAvailableGaugeVec.Collect(ch)
	close(ch)
	for m := range ch {
		var metric dto.Metric
		if err := m.Write(&metric); err != nil {
			t.Fatalf("Write: %v", err)
		}
		for _, l := range metric.GetLabel() {
			if l.GetName() == "node_name" && l.GetValue() == node {
				return true
			}
		}
	}
	return false
}

func TestNewCollectorDeploymentDefersWatch(t *testing.T) {
	registry := prometheus.NewRegistry()
	origRegisterer, origGatherer := prometheus.DefaultRegisterer, prometheus.DefaultGatherer
	prometheus.DefaultRegisterer = registry
	prometheus.DefaultGatherer = registry
	t.Cleanup(func() {
		prometheus.DefaultRegisterer = origRegisterer
		prometheus.DefaultGatherer = origGatherer
	})

	watched := make(chan struct{}, 1)
	restore := SetWatchStarter(func(*Node) { watched <- struct{}{} })
	t.Cleanup(restore)

	t.Setenv("DEPLOY_TYPE", "Deployment")
	n := NewCollector(1)

	select {
	case <-watched:
		t.Fatal("NewCollector started the node watch before StartWatch was called")
	case <-time.After(150 * time.Millisecond):
		// expected: NewCollector must not begin watching on its own.
	}

	n.StartWatch()

	select {
	case <-watched:
		// expected: StartWatch wires up the watch loop.
	case <-time.After(time.Second):
		t.Fatal("StartWatch did not start the node watch within timeout")
	}
}
