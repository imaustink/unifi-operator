package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// DeletionPolicy controls what happens to the UniFi object when the custom resource is deleted.
// +kubebuilder:validation:Enum=Delete;Orphan
type DeletionPolicy string

const (
	// DeletionPolicyDelete removes the object from the UniFi controller.
	DeletionPolicyDelete DeletionPolicy = "Delete"
	// DeletionPolicyOrphan leaves the object on the UniFi controller.
	DeletionPolicyOrphan DeletionPolicy = "Orphan"
)

// ManagementMode decides whether the operator may change the UniFi object.
// +kubebuilder:validation:Enum=Manage;Observe
type ManagementMode string

const (
	// ModeManage creates, updates and (per deletionPolicy) deletes the UniFi object.
	ModeManage ManagementMode = "Manage"
	// ModeObserve binds to the existing UniFi object by name and reports what
	// Manage would change in status.pendingChanges, without changing anything.
	ModeObserve ManagementMode = "Observe"
)

// Condition types and reasons shared by all managed resources.
const (
	ConditionReady = "Ready"

	ReasonSynced             = "Synced"
	ReasonControllerNotReady = "ControllerNotReady"
	ReasonDependencyNotReady = "DependencyNotReady"
	ReasonInvalidSpec        = "InvalidSpec"
	ReasonAmbiguous          = "AmbiguousMatch"
	ReasonAPIError           = "APIError"
	ReasonDeleting           = "Deleting"
	// Observe mode reasons.
	ReasonInSync        = "InSync"
	ReasonDriftDetected = "DriftDetected"
	ReasonNotFound      = "NotFound"
)

// LocalObjectReference references an object in the same namespace.
type LocalObjectReference struct {
	// name of the referenced object.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
}

// SecretKeySelector selects a key of a Secret in the same namespace.
type SecretKeySelector struct {
	// name of the Secret.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`
	// key within the Secret.
	// +kubebuilder:validation:MinLength=1
	Key string `json:"key"`
}

// ManagedSpec holds fields common to every resource that is synced to a UniFi controller.
type ManagedSpec struct {
	// controllerRef names the UnifiController (in the same namespace) to manage this object on.
	// +required
	ControllerRef LocalObjectReference `json:"controllerRef"`

	// deletionPolicy decides whether deleting this resource deletes the object from UniFi.
	// +kubebuilder:default=Delete
	// +optional
	DeletionPolicy DeletionPolicy `json:"deletionPolicy,omitempty"`

	// mode Observe binds to the existing UniFi object (by name) and reports in
	// status.pendingChanges what Manage would change, without writing anything
	// and without deleting on removal. Use it to check an adopted object before
	// handing it to the operator.
	// +kubebuilder:default=Manage
	// +optional
	Mode ManagementMode `json:"mode,omitempty"`

	// fields sets raw UniFi fields on the object, using the API's own field
	// names (e.g. {"mdns_enabled": true}). They are owned like the typed
	// fields: drift is reverted. They may not repeat a field the typed spec
	// already sets. unifi-export fills this with every setting the typed spec
	// doesn't cover, so the resource describes the whole object.
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Type=object
	// +optional
	Fields *runtime.RawExtension `json:"fields,omitempty"`

	// secretFields sets raw UniFi fields from Secrets (in the same namespace),
	// e.g. {"x_password": {"name": "vpn-users", "key": "alice"}}. Use it for
	// passwords and keys, which unifi-export never writes into fields.
	// +optional
	SecretFields map[string]SecretKeySelector `json:"secretFields,omitempty"`
}

// ManagedStatus is the observed state common to every synced resource.
type ManagedStatus struct {
	// id is the UniFi object id (_id) this resource is bound to.
	// +optional
	ID string `json:"id,omitempty"`

	// adopted is true when the object already existed on the controller and was taken over by name.
	// +optional
	Adopted bool `json:"adopted,omitempty"`

	// observedGeneration is the generation last successfully synced.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// lastSyncTime is when the object was last confirmed in sync.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// secretHash is a hash of secret-sourced values last written, used to detect rotations
	// when the controller does not return secrets.
	// +optional
	SecretHash string `json:"secretHash,omitempty"`

	// pendingChanges lists the UniFi fields Manage mode would change. Set in
	// Observe mode; empty when the object already matches the spec.
	// +optional
	PendingChanges []string `json:"pendingChanges,omitempty"`

	// conditions represent the current state of the resource.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Managed is implemented by every resource the generic reconciler syncs to UniFi.
// +kubebuilder:object:generate=false
type Managed interface {
	client.Object
	GetManagedSpec() *ManagedSpec
	GetManagedStatus() *ManagedStatus
}
