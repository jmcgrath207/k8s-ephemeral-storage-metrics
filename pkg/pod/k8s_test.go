package pod

import (
	"reflect"
	"sync"
	"testing"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/cache"
)

func TestGetPodsListOptions(t *testing.T) {
	tests := []struct {
		name              string
		listPodsWithCache bool
		deployAsDaemonSet bool
		currentNodeName   string
		wantResourceVer   string
		wantFieldSelector string
		wantLimit         int64
	}{
		{
			name:              "defaults",
			listPodsWithCache: false,
			deployAsDaemonSet: false,
			currentNodeName:   "",
			wantResourceVer:   "",
			wantFieldSelector: "",
			wantLimit:         500,
		},
		{
			name:              "cache only",
			listPodsWithCache: true,
			deployAsDaemonSet: false,
			currentNodeName:   "",
			wantResourceVer:   "0",
			wantFieldSelector: "",
			wantLimit:         500,
		},
		{
			name:              "daemonset only",
			listPodsWithCache: false,
			deployAsDaemonSet: true,
			currentNodeName:   "node-1",
			wantResourceVer:   "",
			wantFieldSelector: "spec.nodeName=node-1",
			wantLimit:         500,
		},
		{
			name:              "cache + daemonset",
			listPodsWithCache: true,
			deployAsDaemonSet: true,
			currentNodeName:   "node-2",
			wantResourceVer:   "0",
			wantFieldSelector: "spec.nodeName=node-2",
			wantLimit:         500,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := Collector{
				listPodsWithCache: tt.listPodsWithCache,
				deployAsDaemonSet: tt.deployAsDaemonSet,
				currentNodeName:   tt.currentNodeName,
			}
			opts := c.getPodsListOptions()
			if opts.ResourceVersion != tt.wantResourceVer {
				t.Errorf("ResourceVersion = %q, want %q", opts.ResourceVersion, tt.wantResourceVer)
			}
			if opts.FieldSelector != tt.wantFieldSelector {
				t.Errorf("FieldSelector = %q, want %q", opts.FieldSelector, tt.wantFieldSelector)
			}
			if opts.Limit != tt.wantLimit {
				t.Errorf("Limit = %d, want %d", opts.Limit, tt.wantLimit)
			}
		})
	}
}

// fullTestPod returns a *v1.Pod that sets a non-zero value on every field
// the podView readers (getPodData, getContainerData, evictPodByName) read.
// TestTrimPodGetPodDataResult uses it to assert that trimPod preserves
// those fields; if you add a reader field, extend this fixture to set it
// non-zero so a trim that drops it fails the test.
func fullTestPod() *v1.Pod {
	always := v1.ContainerRestartPolicyAlways
	sizeLimit := resource.MustParse("1Gi")
	return &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "p1",
			Namespace:       "ns1",
			UID:             "uid-1",
			ResourceVersion: "42",
			Labels:          map[string]string{"app": "x"},
			Annotations:     map[string]string{"a": "b"},
			ManagedFields:   []metav1.ManagedFieldsEntry{{Manager: "kubectl"}},
		},
		Spec: v1.PodSpec{
			NodeName: "node-1",
			Volumes: []v1.Volume{
				{Name: "scratch", VolumeSource: v1.VolumeSource{EmptyDir: &v1.EmptyDirVolumeSource{SizeLimit: &sizeLimit}}},
				{Name: "tmp", VolumeSource: v1.VolumeSource{EmptyDir: &v1.EmptyDirVolumeSource{}}},
				{Name: "cfg", VolumeSource: v1.VolumeSource{ConfigMap: &v1.ConfigMapVolumeSource{LocalObjectReference: v1.LocalObjectReference{Name: "cfg"}}}},
			},
			Containers: []v1.Container{{
				Name:  "app",
				Image: "app:1",
				Env:   []v1.EnvVar{{Name: "K", Value: "V"}},
				Resources: v1.ResourceRequirements{Limits: v1.ResourceList{
					v1.ResourceCPU:              resource.MustParse("1"),
					v1.ResourceEphemeralStorage: resource.MustParse("2Gi"),
				}},
				VolumeMounts: []v1.VolumeMount{
					{Name: "scratch", MountPath: "/scratch"},
					{Name: "tmp", MountPath: "/tmp"},
					{Name: "cfg", MountPath: "/cfg", ReadOnly: true},
				},
			}},
			InitContainers: []v1.Container{
				{Name: "init", Image: "init:1"},
				{
					Name:          "sidecar",
					RestartPolicy: &always,
					Resources: v1.ResourceRequirements{Limits: v1.ResourceList{
						v1.ResourceEphemeralStorage: resource.MustParse("512Mi"),
					}},
					VolumeMounts: []v1.VolumeMount{{Name: "tmp", MountPath: "/tmp"}},
				},
			},
		},
		Status: v1.PodStatus{Phase: v1.PodRunning, PodIP: "10.0.0.1"},
	}
}

func TestTrimPodPassesThroughNonPods(t *testing.T) {
	tombstone := cache.DeletedFinalStateUnknown{Key: "ns1/p1"}
	got, err := trimPod(tombstone)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !reflect.DeepEqual(got, tombstone) {
		t.Fatalf("got %#v, want tombstone unchanged", got)
	}
}

func TestTrimPodStoresPodView(t *testing.T) {
	obj, err := trimPod(fullTestPod())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	p, ok := obj.(*podView)
	if !ok {
		t.Fatalf("trimPod returned %T, want *podView", obj)
	}
	if p.Name != "p1" || p.Namespace != "ns1" || p.NodeName != "node-1" || p.Phase != v1.PodRunning {
		t.Errorf("unexpected identity/phase: %+v", p)
	}
	if len(p.Volumes) != 2 || p.Volumes[0].Name != "scratch" || p.Volumes[1].Name != "tmp" {
		t.Errorf("want only emptyDir volumes, got %+v", p.Volumes)
	}
	c := p.Containers[0]
	if c.EphemeralLimit == nil || c.EphemeralLimit.Cmp(resource.MustParse("2Gi")) != 0 {
		t.Errorf("ephemeral-storage limit = %v, want 2Gi", c.EphemeralLimit)
	}
	if len(c.VolumeMounts) != 3 || c.VolumeMounts[2] != (volumeMountView{Name: "cfg", MountPath: "/cfg"}) {
		t.Errorf("unexpected volume mounts: %+v", c.VolumeMounts)
	}
	if p.InitContainers[0].RestartPolicy != nil || p.InitContainers[0].EphemeralLimit != nil {
		t.Errorf("plain init container gained fields: %+v", p.InitContainers[0])
	}
	if p.InitContainers[1].RestartPolicy == nil {
		t.Error("sidecar restartPolicy dropped")
	}
}

func TestTrimPodGetPodDataResult(t *testing.T) {
	lookup := make(map[string]pod)
	cr := Collector{
		containerVolumeUsage:            true,
		containerLimitsPercentage:       true,
		containerVolumeLimitsPercentage: true,
		lookup:                          &lookup,
		lookupMutex:                     &sync.RWMutex{},
	}
	obj, err := trimPod(fullTestPod())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cr.getPodData(*obj.(*podView))

	want := pod{containers: []container{
		{
			name:  "app",
			limit: 2 * 1024 * 1024 * 1024,
			emptyDirVolumes: []emptyDirVolumes{
				{name: "scratch", mountPath: "/scratch", sizeLimit: 1024 * 1024 * 1024},
				{name: "tmp", mountPath: "/tmp"},
			},
		},
		{
			name:            "sidecar",
			limit:           512 * 1024 * 1024,
			emptyDirVolumes: []emptyDirVolumes{{name: "tmp", mountPath: "/tmp"}},
		},
	}}
	if got := lookup[podKey("ns1", "p1")]; !reflect.DeepEqual(got, want) {
		t.Fatalf("lookup = %+v, want %+v", got, want)
	}
}

// TestToPodViewFieldDrops asserts that dropping each field populated by
// toPodView/toContainerViews produces a detectable difference in the
// getPodData lookup entry. It guards the podView contract: if a future
// change drops a field from the projection that a reader needs, this test
// fails. Each subtest zeroes one field in a fresh podView and expects the
// resulting lookup to diverge from the baseline.
func TestToPodViewFieldDrops(t *testing.T) {
	want := pod{containers: []container{
		{
			name:  "app",
			limit: 2 * 1024 * 1024 * 1024,
			emptyDirVolumes: []emptyDirVolumes{
				{name: "scratch", mountPath: "/scratch", sizeLimit: 1024 * 1024 * 1024},
				{name: "tmp", mountPath: "/tmp"},
			},
		},
		{
			name:            "sidecar",
			limit:           512 * 1024 * 1024,
			emptyDirVolumes: []emptyDirVolumes{{name: "tmp", mountPath: "/tmp"}},
		},
	}}

	// runGetPodData builds a fresh Collector, runs getPodData on v, and
	// returns the lookup entry for ns1/p1. Each subtest gets an isolated
	// Collector so mutations don't leak.
	runGetPodData := func(v podView) (pod, bool) {
		lookup := make(map[string]pod)
		cr := Collector{
			containerVolumeUsage:            true,
			containerLimitsPercentage:       true,
			containerVolumeLimitsPercentage: true,
			lookup:                          &lookup,
			lookupMutex:                     &sync.RWMutex{},
		}
		cr.getPodData(v)
		got, ok := lookup[podKey("ns1", "p1")]
		return got, ok
	}

	// checkDivergence fails if the entry matches the baseline; dropping a
	// field that a reader uses must change the lookup.
	checkDivergence := func(t *testing.T, v podView, desc string) {
		t.Helper()
		got, ok := runGetPodData(v)
		if !ok {
			t.Fatalf("%s: lookup entry missing, expected divergence from baseline", desc)
		}
		if reflect.DeepEqual(got, want) {
			t.Fatalf("%s: lookup matched baseline; dropping the field did not change the entry", desc)
		}
	}

	// checkMissing fails if the entry is present (Phase != Running).
	checkMissing := func(t *testing.T, v podView, desc string) {
		t.Helper()
		if _, ok := runGetPodData(v); ok {
			t.Fatalf("%s: expected lookup entry absent (pod not Running), got present", desc)
		}
	}

	// freshView returns a fresh *podView from fullTestPod so each subtest
	// mutates its own copy; a shared base would leak slice-header mutations
	// through the shared backing arrays.
	freshView := func() podView {
		return *toPodView(fullTestPod())
	}

	// Baseline: the full projection must match want.
	t.Run("baseline_matches", func(t *testing.T) {
		got, ok := runGetPodData(freshView())
		if !ok {
			t.Fatal("baseline lookup entry missing")
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("baseline lookup = %+v, want %+v", got, want)
		}
	})

	// Pod-level fields.
	t.Run("drop_Phase", func(t *testing.T) {
		v := freshView()
		v.Phase = v1.PodPending
		checkMissing(t, v, "Phase=Pending")
	})
	t.Run("drop_Containers", func(t *testing.T) {
		v := freshView()
		v.Containers = nil
		checkDivergence(t, v, "Containers=nil")
	})
	t.Run("drop_InitContainers", func(t *testing.T) {
		v := freshView()
		v.InitContainers = nil
		checkDivergence(t, v, "InitContainers=nil")
	})
	t.Run("drop_Volumes", func(t *testing.T) {
		v := freshView()
		v.Volumes = nil
		checkDivergence(t, v, "Volumes=nil")
	})

	// Container-level fields: drop on the app container (index 0).
	t.Run("drop_container_Name", func(t *testing.T) {
		v := freshView()
		v.Containers[0].Name = ""
		checkDivergence(t, v, `Containers[0].Name=""`)
	})
	t.Run("drop_container_EphemeralLimit", func(t *testing.T) {
		v := freshView()
		v.Containers[0].EphemeralLimit = nil
		checkDivergence(t, v, "Containers[0].EphemeralLimit=nil")
	})
	t.Run("drop_container_VolumeMounts", func(t *testing.T) {
		v := freshView()
		v.Containers[0].VolumeMounts = nil
		checkDivergence(t, v, "Containers[0].VolumeMounts=nil")
	})
	t.Run("drop_volume_mount_MountPath", func(t *testing.T) {
		v := freshView()
		v.Containers[0].VolumeMounts[0].MountPath = ""
		checkDivergence(t, v, `Containers[0].VolumeMounts[0].MountPath=""`)
	})

	// Volume-level fields: drop the emptyDir SizeLimit on scratch.
	t.Run("drop_volume_EmptyDir", func(t *testing.T) {
		v := freshView()
		v.Volumes[0].EmptyDir = nil
		checkDivergence(t, v, "Volumes[0].EmptyDir=nil")
	})
	t.Run("drop_volume_EmptyDirSizeLimit", func(t *testing.T) {
		v := freshView()
		v.Volumes[0].EmptyDir.SizeLimit = nil
		checkDivergence(t, v, "Volumes[0].EmptyDir.SizeLimit=nil")
	})

	// Sidecar-specific: drop RestartPolicy on the init container (index 1).
	// getPodData filters InitContainers to RestartPolicy=Always, so clearing
	// it removes the sidecar from the lookup.
	t.Run("drop_sidecar_RestartPolicy", func(t *testing.T) {
		v := freshView()
		v.InitContainers[1].RestartPolicy = nil
		checkDivergence(t, v, "InitContainers[1].RestartPolicy=nil")
	})
}

func TestPodViewIsStorable(t *testing.T) {
	indexer := cache.NewIndexer(cache.MetaNamespaceKeyFunc, cache.Indexers{cache.NamespaceIndex: cache.MetaNamespaceIndexFunc})
	obj, err := trimPod(fullTestPod())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if err := indexer.Add(obj); err != nil {
		t.Fatalf("informer store rejected *podView: %v", err)
	}
	got, exists, err := indexer.GetByKey("ns1/p1")
	if err != nil || !exists {
		t.Fatalf("GetByKey(ns1/p1) exists=%v err=%v", exists, err)
	}
	if _, ok := got.(*podView); !ok {
		t.Fatalf("stored %T, want *podView", got)
	}
	byNS, err := indexer.ByIndex(cache.NamespaceIndex, "ns1")
	if err != nil || len(byNS) != 1 {
		t.Fatalf("namespace index = %d items, err=%v", len(byNS), err)
	}
}
