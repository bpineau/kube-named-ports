package controller

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

// GroupSyncer applies all unambiguous declarations to the cluster's instance groups.
type GroupSyncer interface {
	Sync(ctx context.Context, ports map[string]int64, refresh func(context.Context) (map[string]int64, error)) error
}

// Reconciler derives the desired named ports from the Service cache.
type Reconciler struct {
	Reader   client.Reader
	Groups   GroupSyncer
	Interval time.Duration
}

const declarationIndex = "namedPortDeclaration"

func indexDeclaration(obj client.Object) []string {
	if annotated(obj) {
		return []string{"present"}
	}
	return nil
}

func retryLimiter(interval time.Duration) workqueue.TypedRateLimiter[ctrl.Request] {
	if interval == 0 {
		return nil // Let controller-runtime apply its default retry policy.
	}
	// All groups share a queue key. Cap the retry delay so a failure in one
	// group does not postpone drift checks for the others.
	return workqueue.NewTypedWithMaxWaitRateLimiter(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request](), interval)
}

// Reconcile applies the active declarations and schedules the next drift check.
func (r *Reconciler) Reconcile(ctx context.Context, _ ctrl.Request) (ctrl.Result, error) {
	ports, err := r.ports(ctx, ctrl.LoggerFrom(ctx))
	if err != nil {
		return ctrl.Result{}, err
	}
	if len(ports) == 0 {
		return ctrl.Result{}, nil
	}
	refresh := func(ctx context.Context) (map[string]int64, error) {
		// The initial read already reported invalid declarations and conflicts.
		return r.ports(ctx, logr.Discard())
	}
	if err := r.Groups.Sync(ctx, ports, refresh); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: r.Interval}, nil
}

func (r *Reconciler) ports(ctx context.Context, log logr.Logger) (map[string]int64, error) {
	var services corev1.ServiceList
	if err := r.Reader.List(ctx, &services, client.MatchingFields{declarationIndex: "present"}); err != nil {
		return nil, fmt.Errorf("list annotated Services: %w", err)
	}
	return desiredPorts(services.Items, log), nil
}

// SetupWithManager queues a single cluster-wide request for Service changes.
// Each Compute Engine update replaces the group's entire list of named ports.
func (r *Reconciler) SetupWithManager(ctx context.Context, mgr ctrl.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(ctx, &corev1.Service{}, declarationIndex, indexDeclaration); err != nil {
		return fmt.Errorf("index annotated Services: %w", err)
	}
	enqueue := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, obj client.Object) []ctrl.Request {
		if !annotated(obj) {
			return nil
		}
		return []ctrl.Request{{NamespacedName: client.ObjectKey{Name: "cluster"}}}
	})
	changes := predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
		for _, key := range [...]string{portMap, portName, portValue} {
			old, had := e.ObjectOld.GetAnnotations()[key]
			newValue, has := e.ObjectNew.GetAnnotations()[key]
			if had != has || old != newValue {
				return true
			}
		}
		if e.ObjectOld.GetDeletionTimestamp().IsZero() != e.ObjectNew.GetDeletionTimestamp().IsZero() {
			return true
		}
		if _, ok := e.ObjectNew.GetAnnotations()[portMap]; !ok {
			return false
		}
		oldPorts := e.ObjectOld.(*corev1.Service).Spec.Ports
		newPorts := e.ObjectNew.(*corev1.Service).Spec.Ports
		return !slices.EqualFunc(oldPorts, newPorts, func(a, b corev1.ServicePort) bool {
			return a.Name == b.Name && a.NodePort == b.NodePort
		})
	}}
	return ctrl.NewControllerManagedBy(mgr).Named("named_ports").
		WithOptions(controller.Options{RateLimiter: retryLimiter(r.Interval)}).
		Watches(&corev1.Service{}, enqueue, builder.WithPredicates(changes)).
		Complete(r)
}
