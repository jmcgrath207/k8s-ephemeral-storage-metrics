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
