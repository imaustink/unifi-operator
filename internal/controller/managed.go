package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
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
	// ListKeys marks list fields merged element by element (see unifi.ListKeys).
	ListKeys unifi.ListKeys
	// MergeObjects names object-valued fields merged key by key on update
	// (see unifi.MergeObjects), so nested keys the operator doesn't set are
	// kept instead of being dropped with the rest of the object.
	MergeObjects []string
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

// Storer is implemented by kinds whose objects don't live in the plain REST
// collection rest/<Collection()> (client records, devices, site settings, and
// UnifiObject's per-resource collection).
type Storer[T unifiv1alpha1.Managed] interface {
	Store(uc *unifi.Client, obj T) unifi.Store
}

// Releaser is implemented by kinds whose UniFi objects must outlive the
// resource: on deletion, Release's fields are written to the object instead
// of deleting it (nothing is written when Release returns no fields).
type Releaser[T unifiv1alpha1.Managed] interface {
	Release(obj T) unifi.Object
}

// Protector is implemented by kinds with UniFi objects the operator must
// never write or delete (built-in firewall zones, predefined firewall
// policies). Such objects can be adopted in Observe mode; in Manage mode the
// resource is InvalidSpec, and deleting the resource leaves them alone.
type Protector interface {
	// Protected returns why current is built in, or "" when it isn't.
	Protected(current unifi.Object) string
}

// Actor is implemented by kinds that take one-off requests by annotation
// (restart a device, ...). Requests aren't configuration: Act runs in Manage
// and Observe mode alike, on every reconcile, before the desired state is
// computed, and annotation changes trigger a reconcile.
type Actor[T unifiv1alpha1.Managed] interface {
	// Act carries out the requests on obj not acted on yet, records each in
	// obj's status (written before Act returns, so a request is never
	// repeated) and emits an Event for each. An error means it couldn't
	// tell what to do (e.g. the API is down) and is retried.
	Act(ctx context.Context, kube client.Client, rec events.EventRecorder, uc *unifi.Client, obj T) error
}

// protected returns why the kind's object current must not be written, or "".
func (r *ManagedReconciler[T]) protected(current unifi.Object) string {
	if p, ok := any(r.Kind).(Protector); ok && current != nil {
		return p.Protected(current)
	}
	return ""
}

// store returns where obj's UniFi object lives.
func (r *ManagedReconciler[T]) store(uc *unifi.Client, obj T) unifi.Store {
	if s, ok := any(r.Kind).(Storer[T]); ok {
		return s.Store(uc, obj)
	}
	return uc.REST(r.Kind.Collection())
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
	// Recorder emits Events (for kinds that implement Actor); nil emits none.
	Recorder events.EventRecorder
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
	if a, ok := any(r.Kind).(Actor[T]); ok {
		if err := a.Act(ctx, r.Client, r.Recorder, conn.Client, obj); err != nil {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
		}
	}

	desired, err := DesiredFor(ctx, r.Client, conn.Client, r.Kind, obj)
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
	store := r.store(conn.Client, obj)
	collection := store.Name()

	current, reason, err := r.locate(ctx, obj, store, field, name)
	if err != nil {
		after := retryShort
		if reason == unifiv1alpha1.ReasonAmbiguous {
			after = retryLong
		}
		return r.fail(ctx, obj, reason, err, after)
	}

	if spec.Mode == unifiv1alpha1.ModeObserve {
		return r.observe(ctx, obj, conn, collection, current, desired, name)
	}

	// --- act ---
	if why := r.protected(current); why != "" {
		return r.fail(ctx, obj, unifiv1alpha1.ReasonInvalidSpec,
			fmt.Errorf("%s %q (id %s) %s: the operator never changes or deletes it; use mode: Observe",
				collection, name, status.ID, why), 0)
	}
	var action string
	if current == nil && desired.CreateError != nil {
		return r.fail(ctx, obj, unifiv1alpha1.ReasonInvalidSpec, desired.CreateError, 0)
	}
	if current == nil {
		created, err := store.Create(ctx, unifi.Merge(desired.CreateOnly, desired.Fields, desired.Secrets))
		if errors.Is(err, unifi.ErrUnsupported) {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonNotFound,
				fmt.Errorf("no %s matching %q on the controller, and it can't be created from Kubernetes", collection, name), retryLong)
		}
		if err != nil {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
		}
		status.ID, status.Adopted = created.ID(), false
		action = "created"
	} else if changed := drift(current, desired, secretHash, status.SecretHash); len(changed) > 0 {
		full := unifi.MergeObjects(current,
			unifi.MergeKeyed(current, desired.ListKeys, desired.Fields, desired.Secrets), desired.MergeObjects)
		patch := unifi.Object{}
		for _, k := range changed {
			patch[k] = full[k]
		}
		if err := store.Update(ctx, status.ID, full, patch); err != nil {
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
		} else if err := r.remove(ctx, obj, r.store(conn.Client, obj)); err != nil {
			return r.fail(ctx, obj, unifiv1alpha1.ReasonAPIError, err, retryShort)
		}
	}
	controllerutil.RemoveFinalizer(obj, Finalizer)
	return ctrl.Result{}, r.Update(ctx, obj)
}

// remove deletes the UniFi object, or releases it for kinds that implement Releaser.
func (r *ManagedReconciler[T]) remove(ctx context.Context, obj T, store unifi.Store) error {
	log := logf.FromContext(ctx)
	collection, id := store.Name(), obj.GetManagedStatus().ID
	if _, ok := any(r.Kind).(Protector); ok {
		current, err := store.Get(ctx, id)
		if unifi.IsNotFound(err) {
			return nil
		} else if err != nil {
			return err
		}
		if why := r.protected(current); why != "" {
			log.Info("left built-in UniFi object in place", "collection", collection, "id", id, "why", why)
			return nil
		}
	}
	rel, ok := any(r.Kind).(Releaser[T])
	if !ok {
		if err := store.Delete(ctx, id); err != nil && !unifi.IsNotFound(err) {
			return err
		}
		log.Info("deleted UniFi object", "collection", collection, "id", id)
		return nil
	}
	release := rel.Release(obj)
	if len(release) == 0 {
		log.Info("released UniFi object", "collection", collection, "id", id)
		return nil
	}
	current, err := store.Get(ctx, id)
	if unifi.IsNotFound(err) {
		return nil
	} else if err != nil {
		return err
	}
	if err := store.Update(ctx, id, unifi.Merge(current, release), release); err != nil {
		return err
	}
	log.Info("released UniFi object", "collection", collection, "id", id)
	return nil
}

// locate finds the UniFi object this resource is bound to, or adopts one whose
// field (normally "name") equals name. It returns nil when none exists. On
// error, reason is the condition reason.
func (r *ManagedReconciler[T]) locate(ctx context.Context, obj T, store unifi.Store, field, name string) (
	unifi.Object, string, error) {
	log := logf.FromContext(ctx)
	status := obj.GetManagedStatus()
	collection := store.Name()
	if status.ID != "" {
		current, err := store.Get(ctx, status.ID)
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
	matches, err := unifi.FindIn(ctx, store, field, name)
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
func (r *ManagedReconciler[T]) observe(ctx context.Context, obj T, conn *Connection, collection string,
	current unifi.Object, desired *Desired, name string) (ctrl.Result, error) {
	status := obj.GetManagedStatus()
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
	changed := unifi.DiffKeyed(current, d.Fields, d.ListKeys)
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
		For(r.Kind.New(), builder.WithPredicates(r.changed())).
		Named(r.Kind.Name()).
		Watches(&unifiv1alpha1.UnifiController{},
			handler.EnqueueRequestsFromMapFunc(r.dependents("UnifiController")),
			builder.WithPredicates(dependencyChanged()))
	watches := map[string]client.Object{"Secret": &corev1.Secret{}} // secretFields
	maps.Copy(watches, r.Kind.Watches())
	for kind, proto := range watches {
		b = b.Watches(proto, handler.EnqueueRequestsFromMapFunc(r.dependents(kind)), builder.WithPredicates(dependencyChanged()))
	}
	return b.Complete(r)
}

// changed filters updates of the resources themselves. Status writes don't
// change the generation, so they don't re-trigger. Action requests are
// annotations, which don't change it either, so kinds that implement Actor
// also reconcile on annotation changes.
func (r *ManagedReconciler[T]) changed() predicate.Predicate {
	if _, ok := any(r.Kind).(Actor[T]); ok {
		return predicate.Or[client.Object](predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{})
	}
	return predicate.GenerationChangedPredicate{}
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
			for _, ref := range obj.GetManagedSpec().SecretFields {
				deps = append(deps, Dependency{Kind: "Secret", Name: ref.Name})
			}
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

// DesiredFor computes the desired object of a resource: the kind's typed
// fields plus the common spec.fields and spec.secretFields.
func DesiredFor[T unifiv1alpha1.Managed](ctx context.Context, kube client.Client, uc *unifi.Client, kind Kind[T], obj T) (*Desired, error) {
	d, err := kind.Desired(ctx, kube, uc, obj)
	if err != nil {
		return nil, err
	}
	if d.Fields == nil {
		d.Fields = unifi.Object{}
	}
	if d.Secrets == nil {
		d.Secrets = unifi.Object{}
	}
	spec := obj.GetManagedSpec()
	owned := func(k string) bool {
		_, f := d.Fields[k]
		_, s := d.Secrets[k]
		return f || s
	}
	if spec.Fields != nil && len(spec.Fields.Raw) > 0 {
		var extra map[string]any
		if err := json.Unmarshal(spec.Fields.Raw, &extra); err != nil {
			return nil, invalidSpec("spec.fields must be an object: %v", err)
		}
		for k, v := range extra {
			switch {
			case k == "_id" || k == "site_id":
				return nil, invalidSpec("spec.fields may not set %s", k)
			case owned(k):
				return nil, invalidSpec("spec.fields.%s is already set by the typed spec", k)
			}
			d.Fields[k] = v
		}
	}
	for k, ref := range spec.SecretFields {
		if owned(k) {
			return nil, invalidSpec("spec.secretFields.%s is already set by the spec", k)
		}
		v, err := readSecret(ctx, kube, obj.GetNamespace(), ref)
		if err != nil {
			return nil, dependencyNotReady("%s", err)
		}
		d.Secrets[k] = v
	}
	return d, nil
}
