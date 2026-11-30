package pod

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jmcgrath207/k8s-ephemeral-storage-metrics/pkg/dev"
	"github.com/rs/zerolog/log"
	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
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

// podView is the minimal Pod projection the exporter reads and the pod
// informer caches. Readers take podView rather than v1.Pod, so a reader that
// needs another field does not compile until it is added here and populated
// in toPodView.
type podView struct {
	Name           string
	Namespace      string
	Phase          v1.PodPhase
	NodeName       string
	Containers     []containerView
	InitContainers []containerView
	Volumes        []volumeView
}

type containerView struct {
	Name           string
	RestartPolicy  *v1.ContainerRestartPolicy
	EphemeralLimit *resource.Quantity
	VolumeMounts   []volumeMountView
}

type volumeMountView struct {
	Name      string
	MountPath string
}

type volumeView struct {
	Name     string
	EmptyDir *v1.EmptyDirVolumeSource
}

// GetObjectMeta lets the informer store key and namespace-index podView
// through meta.Accessor.
func (p *podView) GetObjectMeta() metav1.Object {
	return &metav1.ObjectMeta{Name: p.Name, Namespace: p.Namespace}
}

// Collector for pod data
func (cr Collector) getPodData(p podView) {
	if p.Phase == v1.PodRunning {
		var collectContainers []container

		for _, x := range p.Containers {
			collectContainers = append(collectContainers, cr.getContainerData(x, p))
		}
		for _, x := range p.InitContainers {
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

	for i := range allPods {
		cr.getPodData(*toPodView(&allPods[i]))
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
			p, ok := obj.(*podView)
			if !ok {
				log.Error().Msgf("podWatch: AddFunc got unexpected type %T", obj)
				return
			}
			cr.getPodData(*p)
		},
		UpdateFunc: func(oldObj, newObj interface{}) {
			p, ok := newObj.(*podView)
			if !ok {
				log.Error().Msgf("podWatch: UpdateFunc got unexpected type %T", newObj)
				return
			}
			cr.getPodData(*p)
		},
		DeleteFunc: func(obj interface{}) {
			p, ok := obj.(*podView)
			if !ok {
				// On a missed delete the informer delivers a DeletedFinalStateUnknown
				// tombstone rather than the *podView; unwrap it before use to avoid a panic.
				tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
				if !ok {
					log.Error().Msgf("podWatch: DeleteFunc got unexpected type %T", obj)
					return
				}
				p, ok = tombstone.Obj.(*podView)
				if !ok {
					log.Error().Msgf("podWatch: tombstone held non-podView %T", tombstone.Obj)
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

// trimPod is the pod informer transform. It stores a *podView instead of the
// full Pod, so the informer cache holds only what the readers use.
func trimPod(obj interface{}) (interface{}, error) {
	p, ok := obj.(*v1.Pod)
	if !ok {
		return obj, nil
	}
	return toPodView(p), nil
}

func toPodView(p *v1.Pod) *podView {
	view := &podView{
		Name:           p.Name,
		Namespace:      p.Namespace,
		Phase:          p.Status.Phase,
		NodeName:       p.Spec.NodeName,
		Containers:     toContainerViews(p.Spec.Containers),
		InitContainers: toContainerViews(p.Spec.InitContainers),
	}
	for _, v := range p.Spec.Volumes {
		if v.EmptyDir != nil {
			view.Volumes = append(view.Volumes, volumeView{Name: v.Name, EmptyDir: v.EmptyDir})
		}
	}
	return view
}

func toContainerViews(cs []v1.Container) []containerView {
	if len(cs) == 0 {
		return nil
	}
	out := make([]containerView, len(cs))
	for i, c := range cs {
		out[i] = containerView{Name: c.Name, RestartPolicy: c.RestartPolicy}
		if q, ok := c.Resources.Limits[v1.ResourceEphemeralStorage]; ok {
			out[i].EphemeralLimit = &q
		}
		if len(c.VolumeMounts) > 0 {
			out[i].VolumeMounts = make([]volumeMountView, len(c.VolumeMounts))
			for j, m := range c.VolumeMounts {
				out[i].VolumeMounts[j] = volumeMountView{Name: m.Name, MountPath: m.MountPath}
			}
		}
	}
	return out
}

// Collector for container data
func (cr Collector) getContainerData(c containerView, p podView) container {

	setContainer := container{}
	setContainer.name = c.Name

	if (cr.containerVolumeUsage || cr.containerVolumeLimitsPercentage) && p.Volumes != nil {
		collectMounts := false

		podMountsMap := make(map[string]float64)
		for _, v := range p.Volumes {
			if v.EmptyDir != nil {
				podMountsMap[v.Name] = 0
				collectMounts = true
				if v.EmptyDir.SizeLimit != nil {
					podMountsMap[v.Name] = v.EmptyDir.SizeLimit.AsApproximateFloat64()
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
	if cr.containerLimitsPercentage && c.EphemeralLimit != nil {
		setContainer.limit = c.EphemeralLimit.AsApproximateFloat64()
	}
	return setContainer
}
