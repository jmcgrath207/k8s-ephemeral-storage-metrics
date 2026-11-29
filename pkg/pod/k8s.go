package pod

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jmcgrath207/k8s-ephemeral-storage-metrics/pkg/dev"
	"github.com/rs/zerolog/log"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/tools/cache"
)

type pod struct {
	containers []container
}

type container struct {
	name            string
	limit           float64
	emptyDirVolumes []emptyDirVolumes
}

type emptyDirVolumes struct {
	name      string
	mountPath string
	sizeLimit float64
}

// Collector for pod data
func (cr Collector) getPodData(p v1.Pod) {
	if p.Status.Phase == "Running" {
		var collectContainers []container

		for _, x := range p.Spec.Containers {
			collectContainers = append(collectContainers, cr.getContainerData(x, p))
		}
		for _, x := range p.Spec.InitContainers {
			if x.RestartPolicy != nil && *x.RestartPolicy == v1.ContainerRestartPolicyAlways {
				collectContainers = append(collectContainers, cr.getContainerData(x, p))
			}
		}

		cr.lookupMutex.Lock()
		(*cr.lookup)[podKey(p.Namespace, p.Name)] = pod{containers: collectContainers}
		cr.lookupMutex.Unlock()
	}
}

func (cr Collector) initGetPodsData() {
	// Init Get List of all pods
	listOpts := cr.getPodsListOptions()

	allPods := make([]v1.Pod, 0, 500)
	for {
		pods, err := dev.Clientset.CoreV1().Pods("").List(context.TODO(), listOpts)
		if err != nil {
			log.Error().Msgf("Error getting pods: %v\n", err)
			os.Exit(1)
		}
		allPods = append(allPods, pods.Items...)
		if pods.Continue == "" {
			break
		}
		listOpts.Continue = pods.Continue
	}

	for _, p := range allPods {
		cr.getPodData(p)
	}
	cr.WaitGroup.Done()

}

func (cr Collector) getPodsListOptions() metav1.ListOptions {
	listOpts := metav1.ListOptions{}
	// ResourceVersion=0 serves from apiserver cache (avoids etcd read),
	// reducing pressure at scale. Combined with Continue pagination the
	// server may return a consistent snapshot from cache.
	if cr.listPodsWithCache {
		listOpts.ResourceVersion = "0"
	}
	if cr.deployAsDaemonSet {
		listOpts.FieldSelector = fmt.Sprintf("spec.nodeName=%s", cr.currentNodeName)
	}
	listOpts.Limit = 500
	return listOpts
}

func (cr Collector) podWatch() {
	cr.WaitGroup.Wait()
	stopCh := make(chan struct{})
	defer close(stopCh)
	var sharedInformerFactory informers.SharedInformerFactory
	if cr.deployAsDaemonSet {
		sharedInformerFactory = informers.NewSharedInformerFactoryWithOptions(dev.Clientset, 0, informers.WithTweakListOptions(func(options *metav1.ListOptions) {
			options.FieldSelector = fmt.Sprintf("spec.nodeName=%s", cr.currentNodeName)
		}))
	} else {
		sharedInformerFactory = informers.NewSharedInformerFactory(dev.Clientset, 0)
	}
	podInformer := sharedInformerFactory.Core().V1().Pods().Informer()
	if err := podInformer.SetTransform(trimPod); err != nil {
		log.Err(err)
		os.Exit(1)
	}

	// Define event handlers for Pod events
	eventHandler := cache.ResourceEventHandlerFuncs{
		AddFunc: func(obj interface{}) {
			p, ok := obj.(*v1.Pod)
			if !ok {
				log.Error().Msgf("podWatch: AddFunc got unexpected type %T", obj)
				return
			}
			cr.getPodData(*p)
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			p, ok := newObj.(*v1.Pod)
			if !ok {
				log.Error().Msgf("podWatch: UpdateFunc got unexpected type %T", newObj)
				return
			}
			cr.getPodData(*p)
		},
		DeleteFunc: func(obj interface{}) {
			p, ok := obj.(*v1.Pod)
			if !ok {
				// On a missed delete the informer delivers a DeletedFinalStateUnknown
				// tombstone rather than the *v1.Pod; unwrap it before use to avoid a panic.
				tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
				if !ok {
					log.Error().Msgf("podWatch: DeleteFunc got unexpected type %T", obj)
					return
				}
				p, ok = tombstone.Obj.(*v1.Pod)
				if !ok {
					log.Error().Msgf("podWatch: tombstone held non-Pod %T", tombstone.Obj)
					return
				}
			}
			cr.lookupMutex.Lock()
			delete(*cr.lookup, podKey(p.Namespace, p.Name))
			cr.lookupMutex.Unlock()
			evictPodByName(*p)
		},
	}

	// Register the event handlers with the informer
	_, err := podInformer.AddEventHandler(eventHandler)
	if err != nil {
		log.Err(err)
		os.Exit(1)
	}

	// Start the informer to begin watching for Pod events
	go sharedInformerFactory.Start(stopCh)

	for {
		time.Sleep(time.Duration(cr.sampleInterval) * time.Second)
		select {
		case <-stopCh:
			log.Error().Msg("Watcher podWatch stopped.")
			os.Exit(1)
		}
	}

}

// trimPod is the pod informer transform. It keeps only the fields getPodData
// and evictPodByName read, so the informer store does not hold full Pod objects.
func trimPod(obj interface{}) (interface{}, error) {
	p, ok := obj.(*v1.Pod)
	if !ok {
		return obj, nil
	}
	var volumes []v1.Volume
	for _, v := range p.Spec.Volumes {
		if v.EmptyDir != nil {
			volumes = append(volumes, v1.Volume{Name: v.Name, VolumeSource: v1.VolumeSource{EmptyDir: v.EmptyDir}})
		}
	}
	return &v1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            p.Name,
			Namespace:       p.Namespace,
			UID:             p.UID,
			ResourceVersion: p.ResourceVersion,
		},
		Spec: v1.PodSpec{
			NodeName:       p.Spec.NodeName,
			Containers:     trimContainers(p.Spec.Containers),
			InitContainers: trimContainers(p.Spec.InitContainers),
			Volumes:        volumes,
		},
		Status: v1.PodStatus{Phase: p.Status.Phase},
	}, nil
}

func trimContainers(cs []v1.Container) []v1.Container {
	if len(cs) == 0 {
		return nil
	}
	out := make([]v1.Container, len(cs))
	for i, c := range cs {
		out[i] = v1.Container{Name: c.Name, RestartPolicy: c.RestartPolicy}
		if q, ok := c.Resources.Limits[v1.ResourceEphemeralStorage]; ok {
			out[i].Resources.Limits = v1.ResourceList{v1.ResourceEphemeralStorage: q}
		}
		if len(c.VolumeMounts) > 0 {
			out[i].VolumeMounts = make([]v1.VolumeMount, len(c.VolumeMounts))
			for j, m := range c.VolumeMounts {
				out[i].VolumeMounts[j] = v1.VolumeMount{Name: m.Name, MountPath: m.MountPath}
			}
		}
	}
	return out
}

// Collector for container data
func (cr Collector) getContainerData(c v1.Container, p v1.Pod) container {

	setContainer := container{}
	setContainer.name = c.Name
	matchKey := v1.ResourceName("ephemeral-storage")

	if (cr.containerVolumeUsage || cr.containerVolumeLimitsPercentage) && p.Spec.Volumes != nil {
		collectMounts := false

		podMountsMap := make(map[string]float64)
		for _, v := range p.Spec.Volumes {
			if v.VolumeSource.EmptyDir != nil {
				podMountsMap[v.Name] = 0
				collectMounts = true
				if v.VolumeSource.EmptyDir.SizeLimit != nil {
					podMountsMap[v.Name] = v.VolumeSource.EmptyDir.SizeLimit.AsApproximateFloat64()
					collectMounts = true
				}
			}
		}

		if collectMounts {
			var collectVolumes []emptyDirVolumes
			for _, volumeMount := range c.VolumeMounts {
				size, ok := podMountsMap[volumeMount.Name]
				if ok {
					collectVolumes = append(collectVolumes, emptyDirVolumes{name: volumeMount.Name, mountPath: volumeMount.MountPath, sizeLimit: size})
				}
			}

			setContainer.emptyDirVolumes = collectVolumes

		}

	}
	if cr.containerLimitsPercentage {
		for key, val := range c.Resources.Limits {
			if key == matchKey {
				setContainer.limit = val.AsApproximateFloat64()
				break
			}
		}
	}
	return setContainer
}
