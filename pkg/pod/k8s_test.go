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

func TestTrimPodDropsUnusedFields(t *testing.T) {
	obj, err := trimPod(fullTestPod())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	p := obj.(*v1.Pod)
	if p.Name != "p1" || p.Namespace != "ns1" || p.UID != "uid-1" || p.ResourceVersion != "42" {
		t.Errorf("identity not kept: %+v", p.ObjectMeta)
	}
	if p.Labels != nil || p.Annotations != nil || p.ManagedFields != nil {
		t.Errorf("metadata not trimmed: %+v", p.ObjectMeta)
	}
	if p.Spec.NodeName != "node-1" || p.Status.Phase != v1.PodRunning || p.Status.PodIP != "" {
		t.Errorf("unexpected spec/status: node=%q phase=%q ip=%q", p.Spec.NodeName, p.Status.Phase, p.Status.PodIP)
	}
	if len(p.Spec.Volumes) != 2 || p.Spec.Volumes[0].Name != "scratch" || p.Spec.Volumes[1].Name != "tmp" {
		t.Errorf("want only emptyDir volumes, got %+v", p.Spec.Volumes)
	}
	c := p.Spec.Containers[0]
	if c.Image != "" || c.Env != nil {
		t.Errorf("container not trimmed: %+v", c)
	}
	if len(c.Resources.Limits) != 1 {
		t.Errorf("want only the ephemeral-storage limit, got %v", c.Resources.Limits)
	}
	if c.VolumeMounts[2].ReadOnly {
		t.Errorf("volume mount not trimmed: %+v", c.VolumeMounts[2])
	}
	if p.Spec.InitContainers[1].RestartPolicy == nil {
		t.Error("sidecar restartPolicy dropped")
	}
}

func TestTrimPodKeepsGetPodDataResult(t *testing.T) {
	newCollector := func() Collector {
		lookup := make(map[string]pod)
		return Collector{
			containerVolumeUsage:            true,
			containerLimitsPercentage:       true,
			containerVolumeLimitsPercentage: true,
			lookup:                          &lookup,
			lookupMutex:                     &sync.RWMutex{},
		}
	}
	full := fullTestPod()
	obj, err := trimPod(full.DeepCopy())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := newCollector()
	want.getPodData(*full)
	got := newCollector()
	got.getPodData(*obj.(*v1.Pod))

	key := podKey("ns1", "p1")
	if _, ok := (*want.lookup)[key]; !ok {
		t.Fatal("full pod not recorded")
	}
	if !reflect.DeepEqual((*got.lookup)[key], (*want.lookup)[key]) {
		t.Fatalf("trimmed pod lookup = %+v, want %+v", (*got.lookup)[key], (*want.lookup)[key])
	}
}
