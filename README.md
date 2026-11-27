# unifi-operator

A standalone Kubernetes operator that manages a UniFi Network setup declaratively
through KRM. No Crossplane, no Terraform, no Upjet: a single controller manager
that talks directly to the UniFi Network API.

| Kind | UniFi object | Short name |
|---|---|---|
| `UnifiController` | Connection to one site of a console (URL, API key) | `unifi` |
| `Network` | Settings > Networks (`networkconf`) | `unet` |
| `WirelessNetwork` | Settings > WiFi (`wlanconf`) | `wifi` |
| `PortForward` | Settings > Routing > Port Forwarding (`portforward`) | `pfwd` |

API group: `unifi.imaustink.github.io/v1alpha1`

## Quick start

```sh
# 1. API key: UniFi OS > Settings > Control Plane > Integrations > Create API Key
kubectl create secret generic unifi-api --from-literal=api-key=<key>
kubectl create secret generic iot-wifi --from-literal=passphrase='<wifi password>'

# 2. Install CRDs and run the operator locally against your current kube context
make install run

# 3. Apply the samples (edit IPs and names first)
kubectl apply -k config/samples
kubectl get unifi,unet,wifi,pfwd
```

To deploy in-cluster: `make docker-build docker-push deploy IMG=<registry>/unifi-operator:<tag>`.

## How it behaves

- **Owned fields only.** Each kind sets a specific set of UniFi fields. Every other field
  on the object (anything you change in the UI that the CRD doesn't model) is preserved on
  update. Drift in owned fields is reverted every `syncInterval` (default 10m) and on every
  spec change.
- **Adoption by name.** If no object is bound yet, the operator looks for an existing UniFi
  object with the same name (`spec.name`, defaulting to `metadata.name`) and takes it over.
  `status.adopted` records that. Two objects with the same name produce an
  `AmbiguousMatch` condition instead of guessing.
- **Deletion.** A finalizer deletes the UniFi object when the resource is deleted.
  Set `spec.deletionPolicy: Orphan` to leave it in place.
- **Out-of-band deletes** are healed: the object is recreated and rebound.
- **Create-only defaults.** Values that are required to create an object but that you may
  reasonably manage in the UI (a WLAN's AP groups, user group and default network) are only
  set on creation unless you set them explicitly in the spec.
- **Secrets.** API keys and WiFi passphrases come from Secrets in the same namespace.
  Rotating a passphrase Secret pushes the new value immediately.
- **References.** `WirelessNetwork.spec.networkRef` waits (`DependencyNotReady`) until the
  referenced `Network` has synced, then binds to its id.

Check `kubectl describe` for the `Ready` condition. Reasons: `Synced`,
`ControllerNotReady`, `DependencyNotReady`, `InvalidSpec`, `AmbiguousMatch`, `APIError`.

## Compatibility

Targets the UniFi Network application's classic REST API (`/api/s/<site>/rest/...`)
authenticated with an API key, which needs **UniFi Network 9.0+**. Use
`apiStyle: UnifiOS` (default) for consoles (UDM, UCG, UDR, UX, Cloud Key Gen2+) and
`apiStyle: Standalone` for a self-hosted Network application.

## Development

```sh
make test        # unit + reconciler tests against an in-memory fake UniFi API
make manifests   # regenerate CRDs/RBAC after editing api/v1alpha1
```

### Adding a new kind

All kinds share one reconcile engine (`internal/controller/managed.go`). A new kind is:

1. A CRD type in `api/v1alpha1` that embeds `ManagedSpec`, uses `ManagedStatus`, and
   implements `GetManagedSpec`/`GetManagedStatus`.
2. A `Kind` adapter naming the UniFi REST collection and mapping the spec to UniFi fields
   in `Desired()` (see `portforward_controller.go`, ~50 lines).
3. One line in `cmd/main.go`.

Natural next kinds: `FirewallPolicy` (zone-based firewall), `TrafficRoute`, `DNSRecord`
(static DNS), `FixedIP` (DHCP reservations via `rest/user`), `RADIUSProfile`, `PortProfile`.
