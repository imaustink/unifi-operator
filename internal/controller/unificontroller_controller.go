package controller

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	unifiv1alpha1 "github.com/imaustink/unifi-operator/api/v1alpha1"
)

const healthInterval = 5 * time.Minute

// UnifiControllerReconciler health-checks UnifiController connections and,
// every observeInterval, reads the site's live state into status.site and
// its Devices' status.observed.
type UnifiControllerReconciler struct {
	client.Client
}

// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=unificontrollers,verbs=get;list;watch
// +kubebuilder:rbac:groups=unifi.imaustink.github.io,resources=unificontrollers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch

// Reconcile verifies the controller is reachable and the API key works.
func (r *UnifiControllerReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var uc unifiv1alpha1.UnifiController
	if err := r.Get(ctx, req.NamespacedName, &uc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	cond := metav1.Condition{Type: unifiv1alpha1.ConditionReady, ObservedGeneration: uc.Generation}
	requeue := healthInterval
	conn, err := Connect(ctx, r.Client, uc.Namespace, uc.Name)
	if err == nil {
		var info map[string]any
		if info, err = conn.Client.SysInfo(ctx); err == nil {
			uc.Status.Version, _ = info["version"].(string)
		}
	}
	if err != nil {
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "Unreachable", err.Error()
		requeue = retryLong
	} else {
		cond.Status, cond.Reason, cond.Message = metav1.ConditionTrue, "Connected", "UniFi Network "+uc.Status.Version
		if every := observeInterval(&uc); every > 0 {
			requeue = min(requeue, every)
			r.observe(ctx, &uc, conn)
		} else {
			r.stopObserving(ctx, &uc)
		}
	}
	meta.SetStatusCondition(&uc.Status.Conditions, cond)
	uc.Status.ObservedGeneration = uc.Generation
	if err := r.Status().Update(ctx, &uc); err != nil {
		return ctrl.Result{}, err
	}
	return ctrl.Result{RequeueAfter: requeue}, nil
}

// observe refreshes status.site and the Devices' status.observed, and
// reports how that went in the Observed condition.
func (r *UnifiControllerReconciler) observe(ctx context.Context, uc *unifiv1alpha1.UnifiController, conn *Connection) {
	cond := metav1.Condition{Type: unifiv1alpha1.ConditionObserved, ObservedGeneration: uc.Generation,
		Status: metav1.ConditionTrue, Reason: "Observed", Message: "live state refreshed every " + observeInterval(uc).String()}
	if err := observe(ctx, r.Client, uc, conn.Client); err != nil {
		logf.FromContext(ctx).Info("Could not read live state", "error", err.Error())
		cond.Status, cond.Reason, cond.Message = metav1.ConditionFalse, "ObserveFailed", err.Error()
	}
	meta.SetStatusCondition(&uc.Status.Conditions, cond)
}

// stopObserving clears what was observed once observeInterval is 0.
func (r *UnifiControllerReconciler) stopObserving(ctx context.Context, uc *unifiv1alpha1.UnifiController) {
	uc.Status.Site = nil
	meta.RemoveStatusCondition(&uc.Status.Conditions, unifiv1alpha1.ConditionObserved)
	if err := patchObserved(ctx, r.Client, uc, func(*unifiv1alpha1.Device) *unifiv1alpha1.DeviceObserved { return nil }); err != nil {
		logf.FromContext(ctx).Info("Could not clear observed Device state", "error", err.Error())
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *UnifiControllerReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&unifiv1alpha1.UnifiController{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Watches(&corev1.Secret{}, handler.EnqueueRequestsFromMapFunc(r.forSecret)).
		Named("unificontroller").
		Complete(r)
}

func (r *UnifiControllerReconciler) forSecret(ctx context.Context, s client.Object) []reconcile.Request {
	var list unifiv1alpha1.UnifiControllerList
	if err := r.List(ctx, &list, client.InNamespace(s.GetNamespace())); err != nil {
		return nil
	}
	var reqs []reconcile.Request
	for _, uc := range list.Items {
		if (uc.Spec.APIKeySecretRef != nil && uc.Spec.APIKeySecretRef.Name == s.GetName()) ||
			(uc.Spec.CredentialsSecretRef != nil && uc.Spec.CredentialsSecretRef.Name == s.GetName()) {
			reqs = append(reqs, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: uc.Namespace, Name: uc.Name}})
		}
	}
	return reqs
}
