package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
	"github.com/imaustink/unifi-operator/internal/unifi"
)

// Finalizer is added to every managed resource so the UniFi object can be cleaned up.
const Finalizer = "unifi.imaustink.github.io/finalizer"

const (
	retryShort = 15 * time.Second
	retryLong  = time.Minute
)

// Desired is what a Kind wants the UniFi object to look like.
type Desired struct {
	// Fields are owned by the operator: drift is detected and corrected.
	Fields unifi.Object
	// Secrets are owned fields sourced from Secrets. When the controller does not
	// return them, rotation is detected by hashing instead of comparing.
	Secrets unifi.Object
	// CreateOnly fields are set on creation only (sensible defaults the user may
	// change in the UI without the operator fighting them).
	CreateOnly unifi.Object
}

// Dependency is another object a resource reads; changes to it re-trigger reconciliation.
type Dependency struct {
	Kind string // "Secret", "Network", ...
	Name string
}

// Kind adapts one CRD to the generic reconciler.
type Kind[T unifiv1alpha1.Managed] interface {
	// Name is the controller name, e.g. "portforward".
	Name() string
	// Collection is the UniFi REST collection, e.g. "portforward".
	Collection() string
	New() T
	NewList() client.ObjectList
	// Desired computes the desired UniFi object. Return a *SpecError to surface a reason.
	Desired(ctx context.Context, kube client.Client, uc *unifi.Client, obj T) (*Desired, error)
	// Dependencies lists objects (other than the UnifiController) this resource reads.
	Dependencies(obj T) []Dependency
	// Watches lists the dependency types to watch, keyed by Dependency.Kind.
	Watches() map[string]client.Object
}

// SpecError is a non-API failure computing the desired state.
type SpecError struct {
	Reason  string
	Message string
	Retry   bool
}

func (e *SpecError) Error() string { return e.Message }

func invalidSpec(format string, args ...any) error {
	return &SpecError{Reason: unifiv1alpha1.ReasonInvalidSpec, Message: fmt.Sprintf(format, args...)}
}

func dependencyNotReady(format string, args ...any) error {
	return &SpecError{Reason: unifiv1alpha1.ReasonDependencyNotReady, Message: fmt.Sprintf(format, args...), Retry: true}
}

// ManagedReconciler syncs one kind of resource to UniFi.
type ManagedReconciler[T unifiv1alpha1.Managed] struct {
	client.Client
	Kind Kind[T]
	// Connector builds UniFi clients; defaults to Connect.
	Connector func(ctx context.Context, kube client.Client, namespace, name string) (*Connection, error)
}

func (r *ManagedReconciler[T]) connect(ctx context.Context, ns, name string) (*Connection, error) {
	if r.Connector != nil {
		return r.Connector(ctx, r.Client, ns, name)
	}
	return Connect(ctx, r.Client, ns, name)
}

// Reconcile implements reconcile.Reconciler.
func (r *ManagedReconciler[T]) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	obj := r.Kind.New()
	if err := r.Get(ctx, req.NamespacedName, obj); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	spec, status := obj.GetManagedSpec(), obj.GetManagedStatus()
	conn, connErr := r.connect(ctx, obj.GetNamespace(), spec.ControllerRef.Name)

	// --- deletion ---
	if !obj.GetDeletionTimestamp().IsZero() {
		if !controllerutil.ContainsFinalizer(obj, Finalizer) {
			return ctrl.Result{}, nil
		}
		if spec.DeletionPolicy != unifiv1alpha1.DeletionPolicyOrphan && status.ID != "" {
			if connErr != nil {
				var gone *controllerGoneError
				if !errors.As(connErr, &gone) {
					return r.fail(ctx, obj, unifiv1alpha1.ReasonControllerNotReady, connErr, retryLong)
				}
				// The UnifiController itself was deleted: nothing we can reach, don't block forever.
				log.Info("UnifiController is gone, orphaning UniFi object", "id", status.ID)
			} else if err := conn.Client.Delete(ctx, r.Kind.Collection(), status.ID); err != nil {
				return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
			} else {
				log.Info("deleted UniFi object", "collection", r.Kind.Collection(), "id", status.ID)
			}
		}
		controllerutil.RemoveFinalizer(obj, Finalizer)
		return ctrl.Result{}, r.Update(ctx, obj)
	}

	if connErr != nil {
		return r.fail(ctx, obj, unifiv1alpha1.ReasonControllerNotReady, connErr, retryLong)
	}
	if controllerutil.AddFinalizer(obj, Finalizer) {
		if err := r.Update(ctx, obj); err != nil {
			return ctrl.Result{}, err
		}
	}

	// --- desired state ---
	desired, err := r.Kind.Desired(ctx, r.Client, conn.Client, obj)
	if err != nil {
		var se *SpecError
		if errors.As(err, &se) {
			after := time.Duration(0)
			if se.Retry {
				after = retryShort
			}
			return r.fail(ctx, obj, se.Reason, err, after)
		}
		return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
	}
	name := desired.Fields.Name()
	secretHash := hashObject(desired.Secrets)
	collection := r.Kind.Collection()

	// --- observe ---
	var current unifi.Object
	if status.ID != "" {
		current, err = conn.Client.Get(ctx, collection, status.ID)
		switch {
		case unifi.IsNotFound(err):
			log.Info("UniFi object disappeared, will recreate", "id", status.ID)
			status.ID, status.Adopted, status.SecretHash = "", false, ""
			current = nil
		case err != nil:
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
		}
	}
	if current == nil {
		matches, err := conn.Client.FindByName(ctx, collection, name)
		if err != nil {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
		}
		if len(matches) > 1 {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAmbiguous,
				fmt.Errorf("%d %s objects are named %q; rename or delete the duplicates", len(matches), collection, name), retryLong)
		}
		if len(matches) == 1 {
			current = matches[0]
			status.ID, status.Adopted, status.SecretHash = current.ID(), true, ""
			log.Info("adopted existing UniFi object", "collection", collection, "name", name, "id", status.ID)
		}
	}

	// --- act ---
	var action string
	if current == nil {
		created, err := conn.Client.Create(ctx, collection, unifi.Merge(desired.CreateOnly, desired.Fields, desired.Secrets))
		if err != nil {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
		}
		status.ID, status.Adopted = created.ID(), false
		action = "created"
	} else if changed := drift(current, desired, secretHash, status.SecretHash); len(changed) > 0 {
		if _, err := conn.Client.Update(ctx, collection, status.ID, unifi.Merge(current, desired.Fields, desired.Secrets)); err != nil {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
		}
		action = fmt.Sprintf("updated %v", changed)
	}
	if action != "" {
		log.Info("synced UniFi object", "collection", collection, "name", name, "id", status.ID, "action", action)
	}

	now := metav1.Now()
	status.SecretHash = secretHash
	status.ObservedGeneration = obj.GetGeneration()
	status.LastSyncTime = &now
	meta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type: unifiv1alpha1.ConditionReady, Status: metav1.ConditionTrue, Reason: unifiv1alpha1.ReasonSynced,
		Message: fmt.Sprintf("%s %q is in sync (id %s)", collection, name, status.ID), ObservedGeneration: obj.GetGeneration(),
	})
	if err := r.Status().Update(ctx, obj); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: conn.SyncInterval}, nil
}

// drift lists owned fields that differ from the controller's copy.
func drift(current unifi.Object, d *Desired, secretHash, lastSecretHash string) []string {
	changed := unifi.Diff(current, d.Fields)
	hashSecrets := false
	for k, v := range d.Secrets {
		if cv, ok := current[k]; ok {
			if len(unifi.Diff(unifi.Object{k: cv}, unifi.Object{k: v})) > 0 {
				changed = append(changed, k)
			}
		} else {
			hashSecrets = true
		}
	}
	if hashSecrets && secretHash != lastSecretHash {
		for k := range d.Secrets {
			if _, ok := current[k]; !ok {
				changed = append(changed, k)
			}
		}
	}
	sort.Strings(changed)
	return changed
}

func (r *ManagedReconciler[T]) fail(ctx context.Context, obj T, reason string, cause error, requeue time.Duration) (ctrl.Result, error) {
	logf.FromContext(ctx).Info("reconcile failed", "reason", reason, "error", cause.Error())
	status := obj.GetManagedStatus()
	meta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type: unifiv1alpha1.ConditionReady, Status: metav1.ConditionFalse, Reason: reason,
		Message: cause.Error(), ObservedGeneration: obj.GetGeneration(),
	})
	if err := r.Status().Update(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

func hashObject(o unifi.Object) string {
	if len(o) == 0 {
		return ""
	}
	b, _ := json.Marshal(o) // map keys are sorted by encoding/json
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// SetupWithManager registers the controller and the watches on its dependencies.
func (r *ManagedReconciler[T]) SetupWithManager(mgr ctrl.Manager) error {
	b := ctrl.NewControllerManagedBy(mgr).
		For(r.Kind.New(), builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named(r.Kind.Name()).
		Watches(&unifiv1alpha1.UnifiController{},
			handler.EnqueueRequestsFromMapFunc(r.dependents("UnifiController")),
			builder.WithPredicates(dependencyChanged()))
	for kind, proto := range r.Kind.Watches() {
		b = b.Watches(proto, handler.EnqueueRequestsFromMapFunc(r.dependents(kind)), builder.WithPredicates(dependencyChanged()))
	}
	return b.Complete(r)
}

// dependents maps a changed dependency to the resources in its namespace that reference it.
func (r *ManagedReconciler[T]) dependents(kind string) handler.MapFunc {
	return func(ctx context.Context, dep client.Object) []reconcile.Request {
		list := r.Kind.NewList()
		if err := r.List(ctx, list, client.InNamespace(dep.GetNamespace())); err != nil {
			logf.FromContext(ctx).Error(err, "listing dependents", "kind", r.Kind.Name())
			return nil
		}
		items, err := meta.ExtractList(list)
		if err != nil {
			return nil
		}
		var reqs []reconcile.Request
		for _, item := range items {
			obj, ok := item.(T)
			if !ok {
				continue
			}
			deps := append(r.Kind.Dependencies(obj), Dependency{Kind: "UnifiController", Name: obj.GetManagedSpec().ControllerRef.Name})
			for _, d := range deps {
				if d.Kind == kind && d.Name == dep.GetName() {
					reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: obj.GetName()}})
					break
				}
			}
		}
		return reqs
	}
}

// dependencyChanged filters out dependency updates that cannot affect dependents
// (e.g. periodic status heartbeats), avoiding reconcile storms.
func dependencyChanged() predicate.Predicate {
	return predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			if _, isSecret := e.ObjectNew.(*corev1.Secret); isSecret {
				return true
			}
			if e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() {
				return true
			}
			if readyStatus(e.ObjectOld) != readyStatus(e.ObjectNew) {
				return true
			}
			o, okOld := e.ObjectOld.(unifiv1alpha1.Managed)
			n, okNew := e.ObjectNew.(unifiv1alpha1.Managed)
			return okOld && okNew && o.GetManagedStatus().ID != n.GetManagedStatus().ID
		},
	}
}

func readyStatus(o client.Object) metav1.ConditionStatus {
	var conds []metav1.Condition
	switch t := o.(type) {
	case *unifiv1alpha1.UnifiController:
		conds = t.Status.Conditions
	case unifiv1alpha1.Managed:
		conds = t.GetManagedStatus().Conditions
	default:
		return ""
	}
	if c := meta.FindStatusCondition(conds, unifiv1alpha1.ConditionReady); c != nil {
		return c.Status
	}
	return ""
}
