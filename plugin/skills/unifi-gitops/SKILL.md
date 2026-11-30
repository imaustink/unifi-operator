---
name: unifi-gitops
description: Bring an existing, hand-configured UniFi network (UDM, UCG, UDR, Cloud Key, self-hosted Network app) under GitOps with unifi-operator, without recreating anything or writing changes to the console along the way. Use when the user wants their UniFi config in git, managed from Kubernetes/Argo CD/Flux, reproducible, or wants to adopt, export, or switch UniFi resources from Observe to Manage.
when_to_use: "Trigger phrases: put my UniFi setup in git, manage UniFi with GitOps, adopt my UDM config, unifi-operator migration, unifi-export, switch UniFi resources to Manage."
argument-hint: "[console URL, e.g. https://192.168.1.1]"
---

# Bring a UniFi network under GitOps

You are helping the user move a live UniFi network into git, managed by
[unifi-operator](https://github.com/imaustink/unifi-operator). The full human guide is
`docs/migrating-to-gitops.md` in that repo; this skill is the agent's checklist for it.
Work in the user's **GitOps repo** (where their Argo CD/Flux manifests live), not in the
operator repo.

## Ground rules (never break these)

1. **The console is production.** Its WAN carries the user's internet, and the cluster's
   access to git. Nothing you do may write to the console until a resource has been proven
   `InSync` with zero writes.
2. **Read-only first.** `unifi-export` and Observe mode only read. Generate resources with
   `mode: Observe` and `deletionPolicy: Orphan`, always.
3. **Never Manage before proof.** Only switch a resource to `mode: Manage` after you have
   seen it `READY True / REASON InSync` in the cluster *and* the operator logs show 0 writes.
4. **Never commit a secret.** No passwords, PSKs, keys, tokens or `.unf` backups in git,
   in commit messages, PR bodies or your output. Secrets go in Kubernetes Secrets, ideally
   from the user's secrets manager. Don't print Secret values; refer to them by name.
5. **Deletion is orphaning.** Never set `deletionPolicy: Delete` unless the user asks.
6. **WAN stays in Observe** unless the user explicitly asks to manage it after you've
   explained the risk (step 8).
7. Follow the repo's own conventions (directory layout, PR flow, branch rules, secret
   tooling). Read its README/AGENTS.md/CLAUDE.md first. Ask before pushing or merging if
   the repo or user hasn't said how they work.

## Step 0: Orient

Find out, from the repo and by asking only what you can't discover:

- GitOps tool (Argo CD or Flux) and where apps/manifests live.
- Whether unifi-operator is already installed (`kubectl get crd | grep unifi.imaustink`,
  `kubectl get unifi -A`) and its version. Use the latest release
  (`gh release list -R imaustink/unifi-operator -L 1`) for anything new.
- The console URL (argument, or ask) and site (usually `default`).
- How secrets reach the cluster (External Secrets + Vault, SOPS, Sealed Secrets, plain).
- That a backup exists or the user will take one in the UI before you start.

## Step 1: Install the operator as two apps

If it isn't installed, add (following the repo's conventions):

- An app for the **chart** `oci://ghcr.io/imaustink/charts/unifi-operator` (CRDs + operator),
  `prune: false`, server-side apply, its own namespace (e.g. `unifi-operator`).
- A **separate** app for a plain directory of UniFi manifests (e.g. `.../unifi/`),
  `prune: false`. Explain: a CRD change plus manifests using it in one app can't sync; in
  two apps the config app shows a brief `ComparisonError ... field not declared in schema`
  and recovers by itself.
- `chart values: unifiController.enabled: false` (the controller lives in the config dir).
- The operator's login: a **local** admin (UniFi OS > Admins & Users, "Restrict to local
  access only", Network admin; ui.com/MFA accounts can't use the local API). The user
  creates it in the UI; you wire the Secret (`username`, `password`) through their secrets
  tooling. Ask the user to supply values; never invent or echo them.
- `001-unificontroller.yaml`: a `UnifiController` named e.g. `home` with `url`, `site`,
  `insecureSkipVerify: true` (self-signed consoles) and `credentialsSecretRef`.
- Backups in the chart values (`backup.enabled: true`, `existingSecret`, `schedule`,
  `keep`, `persistence.storageClass`).

After the user merges/applies: `kubectl -n <ns> get unifi` must be `READY True`. Run one
backup (`kubectl -n <ns> create job --from=cronjob/<release>-backup backup-now`) and check
its log says `wrote ... .unf`. Delete that one-off Job afterwards.

## Step 2: Export

Run `unifi-export` (read-only) into the config directory, one file per kind. Prefer reading
the credentials from the operator's own Secret so nothing is typed or printed:

```sh
NS=unifi-operator SECRET=unifi-login   # adjust
UNIFI_USERNAME="$(kubectl -n $NS get secret $SECRET -o jsonpath='{.data.username}' | base64 -d)" \
UNIFI_PASSWORD="$(kubectl -n $NS get secret $SECRET -o jsonpath='{.data.password}' | base64 -d)" \
go run github.com/imaustink/unifi-operator/cmd/unifi-export@<version> \
  --url <console> --insecure --namespace $NS --controller home --out-dir <config dir>
```

Without Go: the operator image has `/unifi-export` (`docker run --rm --user "$(id -u)"
-v "$PWD/<dir>:/out" -e UNIFI_USERNAME -e UNIFI_PASSWORD --entrypoint /unifi-export
ghcr.io/imaustink/unifi-operator:<version> ... --out-dir /out`). Inside the cluster, drop
`--out-dir` and capture stdout (README, "Bringing an existing network under GitOps").

If the workstation can't reach the console or the user prefers not to expose credentials
locally, use the in-cluster form.

## Step 3: Review the export (report to the user)

From the summary on stderr and the files:

- Counts per kind. **`would change` must be 0**; if not, list each resource and field and
  resolve it with the user before continuing.
- `skipped` objects: say what stays unmanaged and why.
- Secret fields left out: list them (names only). Offer to manage WiFi passphrases via
  `passphraseSecretRef` and other top-level ones via `spec.secretFields`, sourced from the
  secrets manager. The Secret value must equal the current one, or Manage changes it.
- Leak check, and show the user the result:
  `grep -rniE 'psk|passw|secret|token|private|_key' <dir>` must only match field *names*
  in comments/summary or `secretFields`/`passphraseSecretRef` keys, never values.
- WAN (`UnifiObject` `networkconf-internet-*`) and VPN objects: point them out.
- Add a short header comment to each file if the repo likes them (what it holds, mode,
  deletionPolicy), and a README in the config dir describing the layout, the workflow and
  how to rebuild a console from git + backup.

## Step 4: Commit in Observe

Open the change the way the repo works (branch + PR, or as the user says). State plainly in
the PR: everything is `mode: Observe` and `deletionPolicy: Orphan`, so it writes nothing.

## Step 5: Verify (after it syncs)

```sh
kubectl -n $NS get unet,wifi,pfwd,unat,uzone,ufw,resv,udev,uset,uobj \
  -o jsonpath='{range .items[*]}{.kind} {.spec.mode} {.status.conditions[?(@.type=="Ready")].status} {.status.conditions[?(@.type=="Ready")].reason}{"\n"}{end}' | sort | uniq -c
kubectl -n $NS logs deploy/<operator deployment> --since=1h | grep -cE 'synced UniFi object|released|deleted UniFi'
```

Expected: every row `Observe True InSync`, and 0 writes. For anything else:
`kubectl -n $NS get <kind> <name> -o jsonpath='{.status.pendingChanges}'` and
`kubectl describe`. Report counts to the user. On a CRD upgrade the config app's first sync
can fail and retry; that's expected.

## Step 6: Switch to Manage

Only for resources proven in step 5. Change `mode: Observe` to `mode: Manage` (keep WAN in
Observe), update file headers/README to say so, and open the change. After it syncs,
re-run step 5's commands: expect `Manage True Synced` for all of them and still 0 writes.
If anything goes `APIError`, report it with the message; it's a read/compat problem, not a
write (check the troubleshooting table in the guide and the operator's latest release).

## Step 7: Tell the user how life works now

- Change UniFi config in git; UI changes to managed fields are reverted within
  `syncInterval` (10m). Unowned fields are left alone.
- To add something: write a resource (see the operator's `config/samples/`), or create it
  in the UI and re-run the export to get its manifest.
- Backups run nightly; restoring a `.unf` + git rebuilds a console.

## Step 8: WAN (only if the user asks)

Explain first: a bad WAN change can cut the cluster's internet and with it the GitOps
tool's access to git, and in Manage the operator re-applies the broken value over a UI fix.
Mitigations: one WAN per commit, never with failover/load-balancing changes; the stop
switch is disabling the operator's admin account in UniFi OS; optionally own only the WAN
fields they'd change. Switch the secondary/failover WAN first, verify, then the primary.

## Handy facts

- Short names: `unifi`, `unet`, `wifi`, `pfwd`, `unat`, `uzone`, `ufw`, `resv`, `udev`,
  `uset`, `uobj`.
- Adoption keys: name (Network, WirelessNetwork, PortForward, FirewallZone,
  FirewallPolicy, UnifiObject per collection), description (NATRule), MAC
  (DHCPReservation, Device), key (SiteSetting). Duplicate names give `AmbiguousMatch`.
- Devices and site settings are never created or deleted by the operator.
- Built-in firewall zones (Internal, External, Gateway, ...) and predefined firewall
  policies are never written or deleted; the export leaves them out. Moving a network into
  a custom `FirewallZone` takes it out of its old zone.
- `spec.fields` holds every field the typed spec doesn't cover; removing a field from it
  stops managing that field.
- Ready reasons: `Synced`, `InSync`, `ControllerNotReady`, `DependencyNotReady`,
  `InvalidSpec`, `AmbiguousMatch`, `APIError`.
