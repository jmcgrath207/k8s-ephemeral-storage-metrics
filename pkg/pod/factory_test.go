package pod

import (
	"sync"
	"testing"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestFactory(t *testing.T) {
	t.Run("getPodData_running", func(t *testing.T) {
		lookup := make(map[string]pod)
		cr := Collector{
			containerVolumeUsage: true,
			lookup:               &lookup,
			lookupMutex:          &sync.RWMutex{},
		}
		p := podView{
			Name:       "test-pod",
			Namespace:  "ns1",
			Phase:      v1.PodRunning,
			Containers: []containerView{{Name: "c1"}},
		}
		cr.getPodData(p)
		cr.lookupMutex.RLock()
		pd, ok := (*cr.lookup)[podKey("ns1", "test-pod")]
		cr.lookupMutex.RUnlock()
		if !ok {
			t.Fatal("expected pod in lookup")
		}
		if len(pd.containers) != 1 {
			t.Fatalf("expected 1 container, got %d", len(pd.containers))
		}
		if pd.containers[0].name != "c1" {
			t.Fatalf("expected container c1, got %s", pd.containers[0].name)
		}
	})

	t.Run("getPodData_not_running", func(t *testing.T) {
		lookup := make(map[string]pod)
		cr := Collector{
			lookup:      &lookup,
			lookupMutex: &sync.RWMutex{},
		}
		p := podView{
			Name:  "pending-pod",
			Phase: v1.PodPending,
		}
		cr.getPodData(p)
		cr.lookupMutex.RLock()
		_, ok := (*cr.lookup)["pending-pod"]
		cr.lookupMutex.RUnlock()
		if ok {
			t.Fatal("expected no entry for pending pod")
		}
	})

	t.Run("getContainerData_no_flags", func(t *testing.T) {
		cr := Collector{}
		c := containerView{Name: "c1"}
		p := podView{}
		result := cr.getContainerData(c, p)
		if result.name != "c1" {
			t.Fatalf("expected c1, got %s", result.name)
		}
		if result.limit != 0 {
			t.Fatalf("expected limit 0, got %f", result.limit)
		}
		if len(result.emptyDirVolumes) != 0 {
			t.Fatalf("expected 0 volumes, got %d", len(result.emptyDirVolumes))
		}
	})

	t.Run("getContainerData_with_limit", func(t *testing.T) {
		cr := Collector{containerLimitsPercentage: true}
		limit := resource.MustParse("2Gi")
		c := containerView{
			Name:           "c1",
			EphemeralLimit: &limit,
		}
		p := podView{}
		result := cr.getContainerData(c, p)
		if result.limit != 2*1024*1024*1024 {
			t.Fatalf("expected limit 2147483648, got %f", result.limit)
		}
	})

	t.Run("getContainerData_without_limit", func(t *testing.T) {
		cr := Collector{containerLimitsPercentage: true}
		views := toContainerViews([]v1.Container{{
			Name: "c1",
			Resources: v1.ResourceRequirements{
				Limits: v1.ResourceList{
					v1.ResourceCPU: resource.MustParse("1"),
				},
			},
		}})
		p := podView{}
		result := cr.getContainerData(views[0], p)
		if result.limit != 0 {
			t.Fatalf("expected limit 0 when no ephemeral-storage limit, got %f", result.limit)
		}
	})

	t.Run("getContainerData_with_volumes", func(t *testing.T) {
		cr := Collector{containerVolumeUsage: true}
		c := containerView{
			Name: "c1",
			VolumeMounts: []volumeMountView{
				{Name: "vol1", MountPath: "/data"},
			},
		}
		p := podView{
			Volumes: []volumeView{
				{Name: "vol1", EmptyDir: &v1.EmptyDirVolumeSource{
					SizeLimit: resource.NewQuantity(500*1024*1024, resource.BinarySI),
				}},
			},
		}
		result := cr.getContainerData(c, p)
		if len(result.emptyDirVolumes) != 1 {
			t.Fatalf("expected 1 volume, got %d", len(result.emptyDirVolumes))
		}
		if result.emptyDirVolumes[0].name != "vol1" {
			t.Fatalf("expected vol1, got %s", result.emptyDirVolumes[0].name)
		}
		if result.emptyDirVolumes[0].mountPath != "/data" {
			t.Fatalf("expected /data, got %s", result.emptyDirVolumes[0].mountPath)
		}
		if result.emptyDirVolumes[0].sizeLimit != 500*1024*1024 {
			t.Fatalf("expected 524288000, got %f", result.emptyDirVolumes[0].sizeLimit)
		}
	})

	t.Run("getContainerData_volumes_disabled", func(t *testing.T) {
		cr := Collector{containerVolumeUsage: false}
		c := containerView{
			Name: "c1",
			VolumeMounts: []volumeMountView{
				{Name: "vol1", MountPath: "/data"},
			},
		}
		p := podView{
			Volumes: []volumeView{
				{Name: "vol1", EmptyDir: &v1.EmptyDirVolumeSource{}},
			},
		}
		result := cr.getContainerData(c, p)
		if len(result.emptyDirVolumes) != 0 {
			t.Fatalf("expected 0 volumes when containerVolumeUsage disabled, got %d", len(result.emptyDirVolumes))
		}
	})

	t.Run("getPodData_sameNameDifferentNS", func(t *testing.T) {
		lookup := make(map[string]pod)
		cr := Collector{
			lookup:      &lookup,
			lookupMutex: &sync.RWMutex{},
		}
		a := podView{
			Name:       "dup-name",
			Namespace:  "dup-a",
			Phase:      v1.PodRunning,
			Containers: []containerView{{Name: "ca"}},
		}
		b := podView{
			Name:       "dup-name",
			Namespace:  "dup-b",
			Phase:      v1.PodRunning,
			Containers: []containerView{{Name: "cb"}},
		}
		cr.getPodData(a)
		cr.getPodData(b)
		cr.lookupMutex.Lock()
		delete(*cr.lookup, podKey("dup-a", "dup-name"))
		cr.lookupMutex.Unlock()
		cr.lookupMutex.RLock()
		_, okA := (*cr.lookup)[podKey("dup-a", "dup-name")]
		pdB, okB := (*cr.lookup)[podKey("dup-b", "dup-name")]
		cr.lookupMutex.RUnlock()
		if okA {
			t.Fatal("expected dup-a removed from lookup")
		}
		if !okB {
			t.Fatal("expected dup-b to remain in lookup")
		}
		if len(pdB.containers) != 1 || pdB.containers[0].name != "cb" {
			t.Fatalf("dup-b lookup corrupted, got %+v", pdB)
		}
	})

	t.Run("getPodData_sidecar", func(t *testing.T) {
		lookup := make(map[string]pod)
		cr := Collector{
			lookup:      &lookup,
			lookupMutex: &sync.RWMutex{},
		}
		always := v1.ContainerRestartPolicyAlways
		p := podView{
			Name:      "sidecar-pod",
			Namespace: "ns1",
			Phase:     v1.PodRunning,
			InitContainers: []containerView{
				{Name: "init"},
				{Name: "sidecar", RestartPolicy: &always},
			},
			Containers: []containerView{{Name: "c1"}},
		}
		cr.getPodData(p)
		cr.lookupMutex.RLock()
		pd := (*cr.lookup)[podKey("ns1", "sidecar-pod")]
		cr.lookupMutex.RUnlock()
		if len(pd.containers) != 2 || pd.containers[0].name != "c1" || pd.containers[1].name != "sidecar" {
			t.Fatalf("expected containers c1 and sidecar, got %+v", pd.containers)
		}
	})

}
