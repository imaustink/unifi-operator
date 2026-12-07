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
| `NATRule` | Settings > Routing > NAT / Policy Engine > NAT: masquerade, source and destination NAT (v2 API `nat`, matched by description) | `unat` |
| `FirewallZone` | Zone-based firewall zone: a named set of networks (v2 API `firewall/zone`; networks by name) | `uzone` |
| `FirewallPolicy` | Zone-based firewall policy: allow/block/reject from one zone to another, by IP and port (v2 API `firewall-policies`; zones by name) | `ufw` |
| `WireGuardPeer` | A peer ("client") of a WireGuard VPN server: tunnel address, public key, allowed IPs, pre-shared key from a Secret (v2 API `wireguard/<server>/users`, matched by name within the server) | `uwg` |
| `DHCPReservation` | A client's fixed IP, alias, note and local DNS record (`user`) | `resv` |
| `Device` | An adopted AP/switch/gateway: name, LED, radios, port overrides, ... (matched by MAC); live state and actions (restart, upgrade, PoE power-cycle) in status and annotations; firmware version in `spec.firmware` | `udev` |
| `SiteSetting` | One site setting (`rest/setting/<key>`: ntp, mgmt, country, teleport, ...) | `uset` |
| `UnifiObject` | Any other REST collection by name (WAN/VPN networks, VPN accounts, schedules, user groups, RADIUS profiles, routes, firewall groups, ...) | `uobj` |

Every kind also takes `spec.fields`, raw UniFi fields (API names) owned on top of the typed
spec, and `spec.secretFields`, raw fields read from Secrets. With those, a resource can
describe its whole object, and `unifi-export` produces exactly that.

API group: `unifi.imaustink.github.io/v1alpha1`

## Install

```sh
helm install unifi-operator oci://ghcr.io/imaustink/charts/unifi-operator \
  --namespace unifi --create-namespace
```

Then connect it to your console. Create a **local** admin for the operator
(UniFi OS > Admins & Users > Add Admin, "Restrict to local access only", with
Network admin rights; ui.com accounts with MFA can't log in to the local API),
store it, and let the chart create the `UnifiController`:

```sh
kubectl -n unifi create secret generic unifi-login \
  --from-literal=username=<user> --from-literal=password=<password>
helm upgrade unifi-operator oci://ghcr.io/imaustink/charts/unifi-operator -n unifi --reuse-values \
  --set unifiController.enabled=true \
  --set unifiController.url=https://192.168.1.1 \
  --set unifiController.existingSecret=unifi-login
```

or apply one yourself (see `config/samples/`). Then declare what you want:

```sh
kubectl -n unifi create secret generic iot-wifi --from-literal=passphrase='<wifi password>'
kubectl -n unifi apply -k config/samples     # edit IPs and names first
kubectl -n unifi get unifi,unet,wifi,pfwd,resv
```

Chart values worth knowing: `metrics.enabled` / `metrics.serviceMonitor.enabled`,
`leaderElection.enabled`, `rbac.aggregateToDefaultRoles` (grants the built-in
`edit`/`view` roles access to the UniFi resources), `logLevel`, and `resources`.
See [`charts/unifi-operator/values.yaml`](charts/unifi-operator/values.yaml).

### With Argo CD (or Flux)

Keep the `UnifiController` and every `Network`/`WirelessNetwork`/`PortForward`
in a **separate application** from the chart, and leave
`unifiController.enabled: false`. Argo CD validates custom resources against
the CRD already in the cluster, both in its server-side diff and in the sync
dry-run (which it skips only for CRDs that don't exist yet). If a release adds
a CRD field and a resource in the same app uses it, that app can't sync until
the CRD is applied by hand. In separate apps, the chart's app updates the CRDs
on its own and the resources' app recovers on its next comparison.

## Bringing an existing network under GitOps

Nothing has to be recreated. Export what's there, check it in Observe mode,
then hand it over. **[docs/migrating-to-gitops.md](docs/migrating-to-gitops.md)** is the
full walkthrough (Argo CD layout, backups, secrets, verifying, WAN, rebuilding a console,
troubleshooting); this is the short version.

With Claude Code, the `unifi-gitops` skill walks through it with you in your GitOps repo:

```
/plugin install unifi-operator --marketplace imaustink/unifi-operator
```

then ask Claude to bring your UniFi network under GitOps (or run `/unifi-operator:unifi-gitops`).

1. **Export.** `unifi-export` ships in the operator image. It only reads, and
   uses the same Secret as the operator:

   ```sh
   kubectl -n unifi run unifi-export --rm -i --quiet --restart=Never \
     --image=ghcr.io/imaustink/unifi-operator:<version> \
     --overrides='{"spec":{"containers":[{"name":"unifi-export","image":"ghcr.io/imaustink/unifi-operator:<version>",
       "command":["/unifi-export","--url","https://192.168.1.1","--insecure","--namespace","unifi"],
       "env":[{"name":"UNIFI_USERNAME","valueFrom":{"secretKeyRef":{"name":"unifi-login","key":"username"}}},
              {"name":"UNIFI_PASSWORD","valueFrom":{"secretKeyRef":{"name":"unifi-login","key":"password"}}}]}]}}' \
     > unifi.yaml
   ```

   It exports the whole site: networks, WiFi, port forwards, NAT rules,
   firewall zones and policies, DHCP reservations, devices, all site settings
   and the other REST collections.
   Objects a typed kind can't represent (WAN and VPN networks, WPA-Enterprise
   WiFi, ...) fall back to `UnifiObject`, and every field a typed kind doesn't
   own goes into `spec.fields`, so the resources describe the whole
   configuration. Every resource keeps its exact UniFi name (or MAC, or
   setting key) so it is **adopted**, not duplicated, and gets
   `mode: Observe` and `deletionPolicy: Orphan`.

   **Secrets are never exported.** Any field holding a password, key or token
   (by name, at any depth), and any string holding a PEM private key whatever
   its name (plain or base64, like the RADIUS server certificate), is left out
   and stays as it is in UniFi; the
   summary lists them. Manage top-level ones with `secretFields` (or
   `passphraseSecretRef` for WiFi). A field with a secret nested inside, like a
   RADIUS profile's servers, is left out whole, because managing it without the
   secret would overwrite the secret.

   The tool runs each resource back through the operator's own logic and
   lists any field Manage mode would change.

   Run it from a workstation instead with `--out-dir <dir>` to get one file per
   kind (`010-networks.yaml` ... `070-objects.yaml`) and the summary on stderr:
   `go run github.com/imaustink/unifi-operator/cmd/unifi-export@latest --url https://192.168.1.1 --insecure --out-dir unifi/`
   (credentials from `UNIFI_USERNAME`/`UNIFI_PASSWORD` or `UNIFI_API_KEY`).

2. **Observe.** Apply or commit the file. In Observe mode the operator binds to
   each object and reports, without writing anything:

   ```sh
   kubectl -n unifi get unet,wifi,pfwd,resv  # READY True / REASON InSync = nothing would change
   kubectl -n unifi get pfwd plex -o jsonpath='{.status.pendingChanges}'
   ```

3. **Manage.** For each resource that is `InSync`, change `mode: Observe` to
   `mode: Manage` (or delete the line). From then on drift is reverted.
   Switch `deletionPolicy` to `Delete` once you trust the setup.

## How it behaves

- **Owned fields only.** Each kind sets a specific set of UniFi fields. Every other field
  on the object (anything you change in the UI that the CRD doesn't model) is preserved on
  update. Drift in owned fields is reverted every `syncInterval` (default 10m) and on every
  spec change.
- **Adoption by name.** If no object is bound yet, the operator looks for an existing UniFi
  object with the same name (`spec.name`, defaulting to `metadata.name`) and takes it over.
  `status.adopted` records that. Two objects with the same name produce an
  `AmbiguousMatch` condition instead of guessing. `DHCPReservation` is the exception:
  it matches the client record by `spec.mac`.
- **Deletion.** A finalizer deletes the UniFi object when the resource is deleted.
  Set `spec.deletionPolicy: Orphan` to leave it in place. Deleting a `DHCPReservation`
  only removes the reservation (and its local DNS record, if it set one); the client record
  and its history stay in UniFi.
- **Devices and site settings** are never created or deleted: adopt a device in UniFi first;
  deleting a `Device` or `SiteSetting` only stops managing it. Device updates send only the
  changed fields. Radios and port overrides are matched by band and `port_idx`: only the ones
  listed (and the fields they set) are managed.
- **Built-in firewall objects** (the zones Internal, External, Gateway, Vpn, Hotspot and
  Dmz, and every predefined policy) are never written or deleted. They can be adopted in
  Observe mode; in Manage mode the resource reports `InvalidSpec`, and deleting it leaves
  the object in place. `unifi-export` leaves them out.
- **Firewall zones and policies.** `FirewallZone.spec.networks` and
  `FirewallPolicy.spec.source.zone`/`destination.zone` are UniFi names, resolved to ids on
  every sync (`DependencyNotReady` until they exist, `InvalidSpec` if a name is not unique).
  A network is in one zone at a time: putting it in a `FirewallZone` moves it out of its
  old zone (usually Internal), so an observed built-in zone then shows drift.
  **Policy order isn't managed:** UniFi numbers custom policies in creation order and
  ignores `index` on create and update (checked on a UDM Pro, Network 9). A new custom
  zone blocks traffic from and to the other internal zones by default, so a firewall made
  only of `ALLOW` policies above that default doesn't depend on order.
- **Out-of-band deletes** are healed: the object is recreated and rebound.
- **Create-only defaults.** Values that are required to create an object but that you may
  reasonably manage in the UI (a WLAN's AP groups, user group and default network) are only
  set on creation unless you set them explicitly in the spec.
- **Secrets.** API keys and WiFi passphrases come from Secrets in the same namespace.
  Rotating a passphrase Secret pushes the new value immediately.
- **References.** `WirelessNetwork.spec.networkRef` waits (`DependencyNotReady`) until the
  referenced `Network` has synced, then binds to its id. `WireGuardPeer.spec.serverRef`
  does the same with a `UnifiObject` that declares the server network.

Check `kubectl describe` for the `Ready` condition. Reasons: `Synced`,
`ControllerNotReady`, `DependencyNotReady`, `InvalidSpec`, `AmbiguousMatch`, `APIError`.

## WireGuard VPN

A WireGuard server is a network (`purpose: remote-user-vpn`, `vpn_type: wireguard-server`),
so it is declared as a `UnifiObject` of collection `networkconf`. Its peers ("clients" in the
UI) are `WireGuardPeer`s that point at it with `serverRef`:

```yaml
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: UnifiObject
metadata: {name: wireguard}
spec:
  controllerRef: {name: home}
  collection: networkconf
  name: WireGuard
  fields:
    purpose: remote-user-vpn
    vpn_type: wireguard-server
    ip_subnet: 192.168.3.1/24
    local_port: 51820
    wireguard_interface: wan
  secretFields:
    x_wireguard_private_key: {name: wireguard, key: server-private-key}
---
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: WireGuardPeer
metadata: {name: laptop}
spec:
  controllerRef: {name: home}
  serverRef: {name: wireguard}       # or serverName: <UniFi network name>
  interfaceIP: 192.168.3.2           # inside the server's ip_subnet
  publicKey: <wg pubkey output>
  allowedIPs: []                     # extra subnets behind the peer, if it routes any
  presharedKeySecretRef: {name: wireguard, key: laptop-psk}   # optional
```

- The peer waits (`DependencyNotReady`) until the `UnifiObject` has synced, then works
  on the server with that id. A server that isn't a WireGuard server, or an
  `interfaceIP` outside its subnet, is `InvalidSpec`.
- Peers are adopted by `spec.name` (default `metadata.name`) among the server's peers.
- The peer endpoints only take whole peers, so updates send the peer as the controller
  has it with the changes applied. A pre-shared key set in the UI survives updates when
  `presharedKeySecretRef` is unset; when set, the key is owned and rotating the Secret
  pushes it.
- The peer records its server's id in `status.serverID`, and deleting the peer uses
  that id. So the peer is removed from the controller even when the server's
  `UnifiObject` is gone first (deleted with `deletionPolicy: Orphan`, so the network
  stays) or `serverRef` has changed. If the server network itself is gone, its peers
  went with it, and deleting just releases the finalizer.

## Live state and device actions

So that other programs (a dashboard, a web console) can show the network and act on it
through the Kubernetes API alone, the operator also publishes live state in status and
takes device actions as annotations.

### Live state

Every `observeInterval` (on the `UnifiController`, default `1m`; Helm value
`unifiController.observeInterval`), the operator reads `stat/device`, `stat/sta` and
`stat/health` **once per controller**, however many `Device`s there are (and, for
`remoteAccess`, `rest/networkconf`, the `teleport` setting and `v2 clients/active`),
and writes:

- **`UnifiController.status.site`**: the WAN, the client counts, and the ways in from
  away.

  ```yaml
  site:
    wan:
      up: true
      ip: 203.0.113.7
      isp: Example ISP
      latencyMs: 11
      downloadBps: 125000     # current rate, bytes per second
      uploadBps: 25000
      uptime: 86000           # seconds the internet has been up
      availability: "99.98"   # WAN uptime percentage, when UniFi reports it
    clients: {wired: 2, wireless: 1}
    remoteAccess:
    - type: teleport          # or wireguard, openvpn, l2tp
      name: Teleport
      subnet: 192.168.3.1/24
      clients:
      - {name: "UTR 90:41:b2:ac:15:86", ip: 192.168.3.6, uptime: 583, rxBytes: 55055532, txBytes: 264517032}
    - type: wireguard
      name: WireGuard
      subnet: 192.168.5.1/24
      port: 51820
    observedAt: "2026-12-02T10:00:00Z"
  ```

  `wan` is left out when no gateway reports one. `remoteAccess` lists the remote-user
  VPN servers (networks of purpose `remote-user-vpn`) and Teleport that are on, each with
  the clients connected through it now: those of `v2 clients/active` with an address in
  its subnet, and for Teleport also those of type `TELEPORT`. It's left out when the
  controller doesn't serve those (the rest of `status.site` is still written).

- **`Device.status.observed`**: the device's own state, its ports (switches and
  gateways) with the wired clients on each, and its wireless clients (access points).

  ```yaml
  observed:
    state: Connected   # Connected, Disconnected, Upgrading, Provisioning, Adopting, Heartbeat missed, Unknown
    model: US8P60
    type: usw          # uap, usw, ugw, udm, uxg, ...
    version: 7.0.50
    upgradable: true
    upgradeTo: 7.1.26
    ip: 192.168.1.2
    uptime: 3600
    ports:
    - idx: 1
      name: Port 1
      up: true
      speed: 1000      # Mbps
      poe: {capable: true, mode: auto, powerW: "4.20"}   # only on PoE ports
      clients: [{mac: "00:11:22:33:44:01", ip: 192.168.1.50, name: nas}]
    clients:           # on an access point
    - {mac: "00:11:22:33:44:03", ip: 192.168.1.60, name: phone, essid: Home, signal: -52, rxBytes: 123456, txBytes: 654321}
    observedAt: "2026-12-02T10:00:00Z"
  ```

  A client's `name` is its alias in UniFi, or else its hostname. `observed` is unset
  while the device isn't on the controller.

This is separate from `syncInterval`, which only paces drift correction: live state is
written once per interval (one status write per `UnifiController` and per `Device`), and
it works the same in `Manage` and `Observe` mode. The `Observed` condition on the
`UnifiController` says whether the last read worked. `observeInterval: 0s` turns it off
and clears `status.site` and every `status.observed`.

### Device actions

Annotate a `Device` to ask for an action. The value is a token: any non-empty string, such
as the current time. The operator acts once per action and token.

| Annotation | Does | Refused (`Failed`) when |
|---|---|---|
| `unifi.imaustink.github.io/restart` | restarts the device | |
| `unifi.imaustink.github.io/upgrade` | installs the firmware upgrade UniFi offers (for upgrades kept in git, see [Firmware](#firmware)) | no upgrade is available |
| `unifi.imaustink.github.io/power-cycle-port.<idx>` | power-cycles PoE on port `<idx>` | the port doesn't exist, isn't PoE-capable, or has PoE off |
| | | the device isn't on the controller (any action) |

```sh
kubectl annotate device office-switch --overwrite \
  unifi.imaustink.github.io/power-cycle-port.5="$(date -u +%FT%TZ)"
```

The outcome of the latest request of each action is in `status.actions`, and each one
also emits an Event (`ActionSucceeded` or `ActionFailed`):

```yaml
actions:
- name: power-cycle-port.5
  request: "2026-12-02T10:00:00Z"   # the token acted on
  result: Succeeded                 # or Failed
  message: port 5 power-cycled
  time: "2026-12-02T10:00:01Z"
```

- **Requests, not configuration.** Actions are carried out in `Manage` and `Observe` mode
  alike, and annotation changes reconcile the `Device` right away.
- **Once per token.** The operator acts when the annotation's token differs from
  `status.actions[].request` for that action, and never removes the annotation (Argo CD may
  own the object). To ask again, set a new token. A request the controller rejects, or
  that can't reach it, is recorded as `Failed` and not retried.
- **RBAC.** A program that requests actions needs `patch` on `devices` (for the
  annotation) and `get`/`list`/`watch` to read the result; it never writes status:

  ```yaml
  - apiGroups: [unifi.imaustink.github.io]
    resources: [devices, unificontrollers]
    verbs: [get, list, watch]
  - apiGroups: [unifi.imaustink.github.io]
    resources: [devices]
    verbs: [patch]
  ```

  With `rbac.aggregateToDefaultRoles`, the built-in `edit` role already allows this and
  `view` allows reading the live state.

### Firmware

Two ways to upgrade a device's firmware (`spec.firmware` since 0.9.0):

- **The GitOps way: `spec.firmware`.** Say which firmware the device should run, in git,
  and let Argo CD (or Flux) sync it. The operator installs it when the controller offers it.

  ```yaml
  apiVersion: unifi.imaustink.github.io/v1alpha1
  kind: Device
  metadata:
    name: office-switch
  spec:
    controllerRef: {name: home}
    mac: "f4:e2:c6:00:00:02"
    firmware:
      version: "7.1.26"   # or "latest": whatever upgrade the controller offers
  ```

- **The one-off way: the `unifi.imaustink.github.io/upgrade` annotation** (see
  [Device actions](#device-actions)) installs whatever upgrade is offered right now, with
  nothing recorded in git.

Unset, `spec.firmware` leaves firmware unmanaged (the default; `unifi-export` never writes
it). When it is set:

- **Only what's offered, never a downgrade.** When the device runs another version and the
  controller offers exactly `version` as its upgrade (`status.observed.upgradeTo`), or any
  upgrade for `latest`, the operator sends one `devmgr upgrade`. A version that isn't
  offered, older or not out yet, is never installed: the `Firmware` condition says so, and
  what is offered.
- **Once per version.** The upgrade is recorded in `status.actions` as `firmware`, with the
  version as its `request`, and emits an Event (`FirmwareUpgrade`, or
  `FirmwareUpgradeFailed` when the controller refuses it). It isn't sent again while the
  device is upgrading or while that record stands. If the upgrade fails, or the device comes
  back on the old version, nothing is retried: change `spec.firmware` to try again (another
  version, or remove it and set it again, which also clears the record), or use the
  annotation.
- **Observe mode** sends nothing; the condition says what Manage mode would do.

The `Firmware` condition (only while `spec.firmware` is set):

| Status | Reason | When |
|---|---|---|
| `True` | `UpToDate` | the device runs `version` (for `latest`: no upgrade is offered) |
| `False` | `Upgrading` | an upgrade was sent, or the device is upgrading |
| `False` | `NotOffered` | the controller doesn't offer `version`; the message says what it offers |
| `False` | `UpgradePending` | Observe mode: Manage mode would upgrade |
| `False` | `UpgradeFailed` | the upgrade was refused, or the device still runs the old version 15 minutes after it was sent |
| `False` | `DeviceNotFound` | the device isn't on the controller |

```yaml
status:
  actions:
  - name: firmware
    request: "7.1.26"
    result: Succeeded
    message: upgrade from 7.0.50 to 7.1.26 requested
    time: "2026-12-02T10:00:01Z"
  conditions:
  - type: Firmware
    status: "True"
    reason: UpToDate
    message: running 7.1.26
```

A program that wants a device upgraded the GitOps way (balsa's console opens a pull request
setting `spec.firmware.version` to `status.observed.upgradeTo`) needs no UniFi credential
and no write access to the cluster.

## Backups

Configuration in git covers what you manage; a settings backup covers the rest (secrets the
operator never exports, UniFi OS-level state) and is what you restore onto a replacement
console. The chart can run `unifi-backup` (also in the operator image) on a schedule:

```yaml
backup:
  enabled: true
  existingSecret: unifi-login   # a local admin's username/password
  schedule: "0 4 * * *"
  keep: 30
  persistence:
    storageClass: longhorn
```

Each run asks the Network application for a fresh settings backup (`.unf`, a few hundred KB)
and keeps the newest `keep`. A `.unf` holds every secret under weak encryption: keep the
volume private. Restore it in UniFi (Settings > System > Backups > Restore), then the
operator reconnects and reports drift against git.

The volume is in the same cluster, so copy it off the cluster too. `persistence.labels` puts
labels on the claim; with Longhorn, these select it for a recurring backup job:

```yaml
  persistence:
    labels:
      recurring-job.longhorn.io/source: enabled
      recurring-job-group.longhorn.io/<group>: enabled
```

## Compatibility

Targets the UniFi Network application's classic REST API (`/api/s/<site>/rest/...`),
which covers every configurable object. Use `apiStyle: UnifiOS` (default) for
consoles (UDM, UCG, UDR, UX, Cloud Key Gen2+) and `apiStyle: Standalone` for a
self-hosted Network application.

Authentication:

- **`credentialsSecretRef`** (recommended): a local admin's username and
  password. The operator logs in once, keeps the session (cookie and CSRF
  token), and logs in again only when it expires. Works on every version.
- **`apiKeySecretRef`**: an API key sent as `X-API-KEY`. UniFi documents keys
  for its newer Integration API; whether the classic API accepts them depends
  on the firmware. If the controller reports `401 Unauthorized` with a key
  you know is right, switch to credentials.

## Development

```sh
make run         # run the manager against your current kube context
make test        # unit, reconciler and chart tests (no cluster needed)
make lint        # golangci-lint
make test-e2e    # full end-to-end run on a throwaway ferry cluster
```

### Tests

| Layer | Where | Needs |
|---|---|---|
| UniFi client and diffing | `internal/unifi` | nothing |
| Reconcilers: create, adopt, drift, secrets, deletion, dependencies | `internal/controller` | nothing (fake API server + fake kube client) |
| Chart renders, and stays in sync with generated CRDs/RBAC | `test/chart` | `helm` |
| End to end: Helm install, real cluster, operator in a pod | `test/e2e` | a cluster |

The end-to-end suite installs the chart, runs an in-memory UniFi API
(`cmd/fake-unifi`) in the cluster, and checks creation, drift reverts, spec
changes, secret rotation, adoption, both deletion policies, live state,
device actions and WireGuard peers. `hack/e2e.sh`
drives it:

```sh
make test-e2e                          # ferry: creates profile "unifi-e2e", deletes it afterwards
KEEP_CLUSTER=1 make test-e2e           # keep the cluster and resources to poke at
E2E_CLUSTER=kind make test-e2e         # kind (what CI uses; ferry needs macOS on Apple silicon)
E2E_CLUSTER=current make test-e2e      # whatever kubectl points at
```

The fake is useful on its own too: `FAKE_UNIFI_API_KEY=dev go run ./cmd/fake-unifi`
serves the API on `:8080` for `make run` against
`url: http://localhost:8080`. Add `--demo` for live state to look at: a gateway, an
8-port PoE switch (`f4:e2:c6:00:00:02`), an access point, a few clients and WAN health.
It answers `cmd/devmgr` like a console and lists what it accepted at `GET /_fake/devmgr`.

After editing `api/v1alpha1`, run `make manifests generate helm-sync`. CI fails
if generated files are stale.

### Releasing

Push a `vX.Y.Z` tag. `.github/workflows/release.yml` builds a multi-arch image
to `ghcr.io/imaustink/unifi-operator:X.Y.Z`, pushes the chart to
`oci://ghcr.io/imaustink/charts/unifi-operator` at the same version, and
creates a GitHub release.

### Adding a new kind

All kinds share one reconcile engine (`internal/controller/managed.go`). A new kind is:

1. A CRD type in `api/v1alpha1` that embeds `ManagedSpec`, uses `ManagedStatus`, and
   implements `GetManagedSpec`/`GetManagedStatus`.
2. A `Kind` adapter naming the UniFi REST collection and mapping the spec to UniFi fields
   in `Desired()` (see `portforward_controller.go`, ~50 lines).
3. One line in `cmd/main.go`.

Objects outside `rest/<collection>` implement `Storer` (e.g. `NATRule` uses `uc.V2("nat")`
for the v2 API; `uc.V2("firewall-policies", "hits", ...)` also leaves read-only keys out of
updates), and objects not named by `name` implement `Identifier`. Nested objects
that the controller adds its own keys to go in `Desired.MergeObjects`, so updates keep
those keys. Kinds with built-in objects the operator must never write implement
`Protector` (see `firewallzone_controller.go`).

Natural next kinds: `TrafficRoute`, `DNSRecord`
(static DNS), `FixedIP` (DHCP reservations via `rest/user`), `RADIUSProfile`, `PortProfile`.

## License

Apache 2.0. See [LICENSE](LICENSE).
