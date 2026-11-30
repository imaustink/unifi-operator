# Migrating an existing UniFi network to GitOps

This guide takes a UniFi network that is configured by hand in the UniFi UI and puts its
whole configuration in git, managed by unifi-operator, **without recreating anything and
without the operator writing a single change along the way**. It's the path one homelab
took (a UDM Pro with 8 networks and WiFi networks, 24 DHCP reservations, 7 devices and 41
site settings); the numbers below come from that migration.

If you use Claude Code, the [`unifi-gitops` skill](../plugin/skills/unifi-gitops/SKILL.md)
walks through the same steps with you and runs the checks: see
[Using the Claude Code skill](#using-the-claude-code-skill).

## The idea

Every resource goes through three states, and only moves on when the previous one is proven:

1. **Exported**: `unifi-export` reads the live console and writes one Kubernetes resource
   per UniFi object, named so the operator *adopts* the existing object instead of
   creating a new one. It only reads.
2. **Observe**: the operator binds each resource to its object and reports whether
   managing it would change anything (`REASON InSync`), but never writes.
3. **Manage**: once a resource is `InSync`, switching it to Manage writes nothing, because
   git and the console already agree. From then on the operator keeps the console matching
   git.

Throughout, every resource has `deletionPolicy: Orphan`, so deleting a resource (or a whole
file, or the Argo CD app) never deletes anything on the console.

## Before you start

- **A Kubernetes cluster that can reach the console** (e.g. `https://192.168.1.1`), and a
  GitOps tool (this guide uses Argo CD; Flux works the same way).
- **A local admin on the console for the operator**: UniFi OS > Admins & Users > Add Admin,
  *Restrict to local access only*, Network admin rights. ui.com accounts with MFA can't log in
  to the local API.
- **Somewhere for secrets.** Git never holds a secret: WiFi passphrases and the operator's
  login live in Kubernetes Secrets, ideally synced from a secrets manager (Vault + External
  Secrets, SOPS, Sealed Secrets, ...).
- **A backup.** Take one in the UniFi UI (Settings > System > Backups) before you begin.
  Step 2 sets up scheduled ones.

## 1. Install the operator (two apps)

Install the chart and its CRDs in one Argo CD app, and keep your UniFi resources in a
**second** app that points at a plain directory of manifests:

```
apps/unifi-operator.yaml   # chart oci://ghcr.io/imaustink/charts/unifi-operator, prune: false
apps/unifi-config.yaml     # path: unifi/ (your manifests), prune: false
unifi/
  001-unificontroller.yaml
  010-networks.yaml ... 070-objects.yaml   # from unifi-export
```

Why two: when an operator release adds a CRD field and your manifests use it in the same
commit, Argo CD can't validate the manifests until the new CRD is installed. In separate
apps, the chart's app installs the CRD and the config app recovers on its next comparison
(it shows `ComparisonError ... field not declared in schema` for a minute; that's expected).
Use `prune: false` on both: pruning the chart's app could delete a CRD, and with it every
resource of that kind.

Store the operator's login in a Secret (here `unifi-login` with `username` and `password`)
and create the `UnifiController`:

```yaml
# unifi/001-unificontroller.yaml
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: UnifiController
metadata:
  name: home
  namespace: unifi-operator
spec:
  url: https://192.168.1.1
  site: default
  insecureSkipVerify: true          # consoles use a self-signed certificate
  credentialsSecretRef:
    name: unifi-login
```

Check it connects: `kubectl -n unifi-operator get unifi` shows `READY True`.

## 2. Turn on backups

Git will hold the configuration but not its secrets, so a settings backup is what you
restore onto a replacement console. Enable the chart's backup CronJob:

```yaml
# chart values
backup:
  enabled: true
  existingSecret: unifi-login
  schedule: "0 4 * * *"
  keep: 30
  persistence:
    storageClass: longhorn          # any RWO class; the PVC is kept on uninstall
```

Run one now and check it wrote a file:

```sh
kubectl -n unifi-operator create job --from=cronjob/unifi-operator-backup backup-now
kubectl -n unifi-operator logs job/backup-now   # wrote /backups/unifi-<time>-<version>.unf (...)
```

A `.unf` contains every secret under weak encryption: keep that volume private.

## 3. Export

`unifi-export` writes the whole site as manifests, one file per kind:

```sh
export UNIFI_USERNAME=<operator admin> UNIFI_PASSWORD=<password>   # or UNIFI_API_KEY
go run github.com/imaustink/unifi-operator/cmd/unifi-export@latest \
  --url https://192.168.1.1 --insecure --namespace unifi-operator --out-dir unifi/
```

or, without Go, with the operator image (it's also in there):

```sh
docker run --rm --user "$(id -u)" -v "$PWD/unifi:/out" \
  -e UNIFI_USERNAME -e UNIFI_PASSWORD --entrypoint /unifi-export \
  ghcr.io/imaustink/unifi-operator:<version> \
  --url https://192.168.1.1 --insecure --namespace unifi-operator --out-dir /out
```

Without `--out-dir` it writes everything to stdout as one file, which is handy for running
it inside the cluster (see the [README](../README.md#bringing-an-existing-network-under-gitops)).

It prints a summary like:

```
networks: 2, WiFi networks: 3, port forwards: 3, DHCP reservations: 24, devices: 7,
settings: 41, other objects: 9, skipped: 0, would change: 0
fields holding secrets, left out and unmanaged (use secretFields to manage top-level ones):
  WirelessNetwork/homelab: x_passphrase
  UnifiObject/networkconf-vpn-server: x_ipsec_pre_shared_key
  ...
```

What you get:

| File | Kind | Matched by |
|---|---|---|
| `010-networks.yaml` | `Network` (LANs/VLANs) | name |
| `020-wifi.yaml` | `WirelessNetwork` | name (SSID) |
| `030-port-forwards.yaml` | `PortForward` | name |
| `035-nat-rules.yaml` | `NATRule` (Network 9+; predefined rules left out) | description |
| `036-firewall-zones.yaml` | `FirewallZone` (custom zones, networks by name; built-in zones left out) | name |
| `037-firewall-policies.yaml` | `FirewallPolicy` (custom policies, zones by name; predefined ones left out) | name |
| `040-dhcp-reservations.yaml` | `DHCPReservation` (fixed IPs, aliases, local DNS) | client MAC |
| `050-devices.yaml` | `Device` (APs, switches, gateway: name, LEDs, radios, ports, ...) | MAC |
| `060-site-settings.yaml` | `SiteSetting` (one per settings key) | key |
| `070-objects.yaml` | `UnifiObject` (WAN and VPN networks, VPN users, schedules, groups, ...) | collection + name |

Every field a typed spec doesn't cover is in `spec.fields`, so each resource describes its
whole object. All resources start in `mode: Observe` with `deletionPolicy: Orphan`.

### Review it

- **`would change` should be 0.** Anything listed there is a field the export can't
  reproduce exactly. Look at it before going further; it will show up as pending in step 5.
- **`skipped`** objects (no name to adopt them by, or an unexpected key) stay unmanaged.
- **Secrets.** Every field holding a password, key or token is left out and stays as it is
  on the console; the summary lists them. `grep -iE 'psk|passw|secret|token|private'` on the
  files should only find field names, never values. A field with a secret nested inside (a
  RADIUS profile's servers, for example) is left out whole, because managing it without the
  secret would overwrite the secret.
- **WAN connections** (`UnifiObject` `networkconf-internet-*`). Read
  [WAN connections](#wan-connections) before you ever switch them to Manage.

### WiFi passphrases (optional)

Passphrases aren't exported, so WiFi networks start with the passphrase unmanaged (the
console keeps it). To manage one, put it in a Secret and reference it:

```yaml
spec:
  passphraseSecretRef: { name: unifi-wifi, key: homelab }
```

Keep the Secret's value identical to the current passphrase, or switching to Manage changes
the password on every client. The same pattern works for any top-level secret field with
`spec.secretFields`.

## 4. Commit in Observe

Commit the files to the directory the config app watches and let it sync. Nothing is
written to the console: Observe only reads.

## 5. Prove nothing would change

```sh
kubectl -n unifi-operator get unet,wifi,pfwd,resv,udev,uset,uobj
# every row: READY True, REASON InSync

kubectl -n unifi-operator get pfwd plex -o jsonpath='{.status.pendingChanges}'   # for anything not InSync

kubectl -n unifi-operator logs deploy/unifi-operator | grep -cE 'synced UniFi object|released|deleted UniFi'
# 0: the operator has written nothing
```

A resource that isn't `InSync` lists the fields Manage would change. Either fix git to
match the console (usually: re-export), or decide the console is wrong and let Manage fix it.

## 6. Switch to Manage

Change `mode: Observe` to `mode: Manage` for every resource that is `InSync` (keep WAN in
Observe for now), commit, and check again:

```sh
kubectl -n unifi-operator get unet,wifi,pfwd,resv,udev,uset,uobj   # READY True, REASON Synced
kubectl -n unifi-operator logs deploy/unifi-operator --since=10m | grep -cE 'synced UniFi object|released|deleted UniFi'   # still 0
```

Zero writes again, because everything already matched. You can do this in batches (one
file per commit) if you prefer.

From now on:

- **Change things in git.** A change in the UniFi UI to a managed field is reverted within
  `syncInterval` (default 10 minutes).
- **Fields you don't own are left alone.** Remove a field from `spec.fields` and the operator
  stops managing it; the console keeps its value.
- **Deleting a resource orphans the object.** Switch a resource to `deletionPolicy: Delete`
  only when you want removing it from git to remove it from the console.
- **New things**: write a resource by hand (see `config/samples/`), or create it in the UI
  and re-export to get its manifest.

## WAN connections

Managing the WAN works the same way, but a bad WAN change has a property nothing else has:
it can cut the cluster's internet, and with it your GitOps tool's access to git, so the fix
can't arrive through git. Worse, if you then fix it in the UniFi UI, a managed resource puts
the broken value back. If you manage WAN:

- **Change one WAN per commit**, and never a WAN together with load-balancing or failover
  settings. With a second WAN in failover, a broken change to one keeps you online.
- **Know your stop switch before you need it**: disable the operator's admin account in
  UniFi OS (every write stops immediately), then fix the WAN in the UI, then fix git and
  re-enable the account. Editing the resource or scaling the operator down doesn't stick
  while Argo CD's self-heal is on.
- Consider owning only the WAN fields you'd actually change (type, VLAN, DNS, failover
  weight) in `spec.fields`, leaving the rest unmanaged.

Keeping WAN in Observe is a perfectly good choice: git still records it (for rebuilding a
console) and reports drift.

## Rebuilding a console

1. Set up the new console and adopt the devices (the operator never adopts or creates
   devices).
2. Restore the newest `.unf` from the backup volume (Settings > System > Backups > Restore).
   That brings back the secrets git doesn't hold.
3. Point the `UnifiController` at it. Resources re-bind by name/MAC/key and report or fix any
   drift against git.

Not in git and not in a Network backup: UniFi OS itself (admins, remote access) and the
console's initial setup.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| Config app `ComparisonError: ... field not declared in schema` after an upgrade | The new CRD isn't installed yet. Resolves itself once the chart's app syncs (keep the two apps separate). |
| `READY False`, `APIError ... 401` on the `UnifiController` | Wrong login, a ui.com/MFA account, or an API key the classic API doesn't accept. Use a local admin with `credentialsSecretRef`. |
| `AmbiguousMatch` | Two objects on the console have the same name. Rename one in the UI. |
| `APIError ... 400 api.err.InvalidObject` on a `UnifiObject` | Older operator versions couldn't read some legacy collections (e.g. `wlangroup`) by id. Fixed in 0.5.1. |
| `InSync` in Observe but a resource keeps changing in Manage | Something else writes that field (another controller, a UniFi feature, a firmware upgrade migrating a value). Drop the field from `spec.fields` or align git with it. |

## Using the Claude Code skill

The repository ships a Claude Code plugin with a `unifi-gitops` skill that guides an agent
through this guide in your GitOps repo: it checks prerequisites, runs the export, reviews it
for secrets and pending changes, writes the Argo CD apps, and refuses to switch anything to
Manage until it has seen it `InSync` with zero writes.

```
/plugin install unifi-operator --marketplace imaustink/unifi-operator
```

(On Claude Code older than 2.1.275: `/plugin marketplace add imaustink/unifi-operator`, then
`/plugin install unifi-operator@unifi-operator`.)

Then, in your GitOps repo, ask Claude to "bring my UniFi network under GitOps", or run
`/unifi-operator:unifi-gitops`. To use it without the plugin system, copy
`plugin/skills/unifi-gitops/` to `~/.claude/skills/unifi-gitops/`.
