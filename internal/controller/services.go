package controller

import (
	"context"
	"fmt"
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

// Reconciler computes desired state from a synchronized Service cache.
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
	// One failing group retries the shared cluster key. Healthy groups still
	// need their drift check within the configured interval.
	return workqueue.NewTypedWithMaxWaitRateLimiter(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request](), interval)
}

// Reconcile enforces the active declarations, then schedules a cloud drift check.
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

// SetupWithManager maps declarations from every namespace onto one workqueue key.
// All Services contribute to the same replace-all Compute API request.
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
		return e.ObjectOld.GetDeletionTimestamp().IsZero() != e.ObjectNew.GetDeletionTimestamp().IsZero()
	}}
	return ctrl.NewControllerManagedBy(mgr).Named("named_ports").
		WithOptions(controller.Options{RateLimiter: retryLimiter(r.Interval)}).
		Watches(&corev1.Service{}, enqueue, builder.WithPredicates(changes)).
		Complete(r)
}
