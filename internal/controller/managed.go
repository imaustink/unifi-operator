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
	// CreateError, when set, means the spec can adopt an existing object but
	// cannot create a new one (e.g. a WiFi network without a passphrase).
	CreateError error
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

// Identifier is implemented by kinds whose UniFi objects are matched by a
// field other than "name" (e.g. client records by "mac").
type Identifier interface {
	Identity(d *Desired) (field, value string)
}

// Creator is implemented by kinds whose objects are not created with
// POST rest/<collection>.
type Creator interface {
	Create(ctx context.Context, uc *unifi.Client, obj unifi.Object) (unifi.Object, error)
}

// Releaser is implemented by kinds whose UniFi objects must outlive the
// resource: on deletion, Release's fields are written to the object instead
// of deleting it.
type Releaser[T unifiv1alpha1.Managed] interface {
	Release(obj T) unifi.Object
}

// identity returns the field and value that bind a resource to its UniFi object.
func (r *ManagedReconciler[T]) identity(d *Desired) (string, string) {
	if id, ok := any(r.Kind).(Identifier); ok {
		return id.Identity(d)
	}
	return "name", d.Fields.Name()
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

	if !obj.GetDeletionTimestamp().IsZero() {
		return r.finalize(ctx, obj, conn, connErr)
	}

	if connErr != nil {
		return r.fail(ctx, obj, unifiv1alpha1.ReasonControllerNotReady, connErr, retryLong)
	}
	if controllerutil.AddFinalizer(obj, Finalizer) {
		if err := r.Update(ctx, obj); err != nil {
			return ctrl.Result{}, err
		}
	}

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
	field, name := r.identity(desired)
	secretHash := hashObject(desired.Secrets)
	collection := r.Kind.Collection()

	current, reason, err := r.locate(ctx, obj, conn, field, name)
	if err != nil {
		after := retryShort
		if reason == unifiv1alpha1.ReasonAmbiguous {
			after = retryLong
		}
		return r.fail(ctx, obj, reason, err, after)
	}

	if spec.Mode == unifiv1alpha1.ModeObserve {
		return r.observe(ctx, obj, conn, current, desired, name)
	}

	// --- act ---
	var action string
	if current == nil && desired.CreateError != nil {
		return r.fail(ctx, obj, unifiv1alpha1.ReasonInvalidSpec, desired.CreateError, 0)
	}
	if current == nil {
		create := conn.Client.Create
		if c, ok := any(r.Kind).(Creator); ok {
			create = func(ctx context.Context, _ string, o unifi.Object) (unifi.Object, error) {
				return c.Create(ctx, conn.Client, o)
			}
		}
		created, err := create(ctx, collection, unifi.Merge(desired.CreateOnly, desired.Fields, desired.Secrets))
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
	status.PendingChanges = nil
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

// finalize handles a resource being deleted: deletes the UniFi object unless
// it is orphaned or only observed, then releases the finalizer.
func (r *ManagedReconciler[T]) finalize(ctx context.Context, obj T, conn *Connection, connErr error) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	if !controllerutil.ContainsFinalizer(obj, Finalizer) {
		return ctrl.Result{}, nil
	}
	spec, status := obj.GetManagedSpec(), obj.GetManagedStatus()
	if spec.DeletionPolicy != unifiv1alpha1.DeletionPolicyOrphan && spec.Mode != unifiv1alpha1.ModeObserve &&
		status.ID != "" {
		if connErr != nil {
			var gone *controllerGoneError
			if !errors.As(connErr, &gone) {
				return r.fail(ctx, obj, unifiv1alpha1.ReasonControllerNotReady, connErr, retryLong)
			}
			// The UnifiController itself was deleted: nothing we can reach, don't block forever.
			log.Info("UnifiController is gone, orphaning UniFi object", "id", status.ID)
		} else if err := r.remove(ctx, obj, conn); err != nil {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
		}
	}
	controllerutil.RemoveFinalizer(obj, Finalizer)
	return ctrl.Result{}, r.Update(ctx, obj)
}

// remove deletes the UniFi object, or releases it for kinds that implement Releaser.
func (r *ManagedReconciler[T]) remove(ctx context.Context, obj T, conn *Connection) error {
	log := logf.FromContext(ctx)
	collection, id := r.Kind.Collection(), obj.GetManagedStatus().ID
	rel, ok := any(r.Kind).(Releaser[T])
	if !ok {
		if err := conn.Client.Delete(ctx, collection, id); err != nil {
			return err
		}
		log.Info("deleted UniFi object", "collection", collection, "id", id)
		return nil
	}
	current, err := conn.Client.Get(ctx, collection, id)
	if unifi.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if _, err := conn.Client.Update(ctx, collection, id, unifi.Merge(current, rel.Release(obj))); err != nil {
		return err
	}
	log.Info("released UniFi object", "collection", collection, "id", id)
	return nil
}

// locate finds the UniFi object this resource is bound to, or adopts one whose
// field (normally "name") equals name. It returns nil when none exists. On
// error, reason is the condition reason.
func (r *ManagedReconciler[T]) locate(ctx context.Context, obj T, conn *Connection, field, name string) (
	unifi.Object, string, error) {
	log := logf.FromContext(ctx)
	status := obj.GetManagedStatus()
	collection := r.Kind.Collection()
	if status.ID != "" {
		current, err := conn.Client.Get(ctx, collection, status.ID)
		switch {
		case err == nil:
			return current, "", nil
		case unifi.IsNotFound(err):
			log.Info("UniFi object disappeared, will recreate", "id", status.ID)
			status.ID, status.Adopted, status.SecretHash = "", false, ""
		default:
			return nil, unifiv1alpha1.ReasonAPIError, err
		}
	}
	matches, err := conn.Client.FindBy(ctx, collection, field, name)
	if err != nil {
		return nil, unifiv1alpha1.ReasonAPIError, err
	}
	switch len(matches) {
	case 0:
		return nil, "", nil
	case 1:
		status.ID, status.Adopted, status.SecretHash = matches[0].ID(), true, ""
		log.Info("adopted existing UniFi object", "collection", collection, "name", name, "id", status.ID)
		return matches[0], "", nil
	default:
		return nil, unifiv1alpha1.ReasonAmbiguous,
			fmt.Errorf("%d %s objects have %s %q; rename or delete the duplicates", len(matches), collection, field, name)
	}
}

// observe reports what Manage mode would do, without writing to UniFi.
func (r *ManagedReconciler[T]) observe(ctx context.Context, obj T, conn *Connection, current unifi.Object,
	desired *Desired, name string) (ctrl.Result, error) {
	status := obj.GetManagedStatus()
	collection := r.Kind.Collection()
	cond := metav1.Condition{Type: unifiv1alpha1.ConditionReady, ObservedGeneration: obj.GetGeneration()}
	if current == nil {
		status.PendingChanges = []string{"(create)"}
		cond.Status, cond.Reason = metav1.ConditionFalse, unifiv1alpha1.ReasonNotFound
		cond.Message = fmt.Sprintf("no %s matching %q on the controller; Manage mode would create it", collection, name)
	} else {
		// Secrets the API doesn't return can't be compared, so only report
		// secret fields the controller actually exposes.
		changed := drift(current, desired, "", "")
		status.PendingChanges = changed
		if len(changed) == 0 {
			cond.Status, cond.Reason = metav1.ConditionTrue, unifiv1alpha1.ReasonInSync
			cond.Message = fmt.Sprintf("observing %s %q (id %s): matches the spec; Manage mode would change nothing",
				collection, name, status.ID)
		} else {
			cond.Status, cond.Reason = metav1.ConditionFalse, unifiv1alpha1.ReasonDriftDetected
			cond.Message = fmt.Sprintf("observing %s %q (id %s): Manage mode would change %v",
				collection, name, status.ID, changed)
		}
	}
	now := metav1.Now()
	status.LastSyncTime = &now
	status.ObservedGeneration = obj.GetGeneration()
	meta.SetStatusCondition(&status.Conditions, cond)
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

// PendingChanges returns the fields Manage mode would change on current to
// reach desired (secret fields the API doesn't return are not compared).
func PendingChanges(current unifi.Object, desired *Desired) []string {
	return drift(current, desired, "", "")
}
