//go:build e2e

// Package e2e installs the Helm chart into a real cluster, points the operator at
// an in-cluster fake UniFi API, and drives every resource kind through its
// lifecycle. Run it with `make test-e2e` (ferry) or see hack/e2e.sh.
//
// Required environment: E2E_CONTEXT, E2E_OPERATOR_IMAGE, E2E_FAKE_IMAGE.
// Optional: E2E_NAMESPACE (default unifi-e2e), E2E_KEEP=1 to leave resources behind.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	apiKey   = "e2e-api-key"
	username = "e2e-operator"
	password = "e2e-password"
)

var (
	kubeContext   = os.Getenv("E2E_CONTEXT")
	namespace     = envOr("E2E_NAMESPACE", "unifi-e2e")
	operatorImage = os.Getenv("E2E_OPERATOR_IMAGE")
	fakeImage     = os.Getenv("E2E_FAKE_IMAGE")
)

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func run(t *testing.T, stdin string, name string, args ...string) string {
	t.Helper()
	out, err := tryRun(stdin, name, args...)
	if err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return out
}

func tryRun(stdin string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	return buf.String(), err
}

func kubectl(t *testing.T, args ...string) string {
	t.Helper()
	return run(t, "", "kubectl", append([]string{"--context", kubeContext, "-n", namespace}, args...)...)
}

func apply(t *testing.T, manifest string) {
	t.Helper()
	run(t, manifest, "kubectl", "--context", kubeContext, "-n", namespace, "apply", "-f", "-")
}

// eventually polls fn until it returns nil or the timeout elapses.
func eventually(t *testing.T, timeout time.Duration, what string, fn func() error) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var err error
	for time.Now().Before(deadline) {
		if err = fn(); err == nil {
			return
		}
		time.Sleep(2 * time.Second)
	}
	t.Fatalf("timed out after %s waiting for %s: %v", timeout, what, err)
}

func jsonpath(kind, name, path string) (string, error) {
	return tryRun("", "kubectl", "--context", kubeContext, "-n", namespace, "get", kind, name, "-o", "jsonpath="+path)
}

func waitReady(t *testing.T, kind, name string) {
	t.Helper()
	eventually(t, 2*time.Minute, kind+"/"+name+" Ready", func() error {
		s, err := jsonpath(kind, name, `{.status.conditions[?(@.type=="Ready")].status}`)
		if err != nil || s != "True" {
			msg, _ := jsonpath(kind, name, `{.status.conditions[?(@.type=="Ready")].message}`)
			return fmt.Errorf("ready=%q: %s", s, msg)
		}
		return nil
	})
}

// fakeAPI talks to the in-cluster fake UniFi through a kubectl port-forward.
type fakeAPI struct {
	root, base string
	stop       func()
}

// devmgr returns the cmd/devmgr commands the fake accepted (a fake-only endpoint).
func (f *fakeAPI) devmgr() ([]map[string]any, error) {
	req, _ := http.NewRequest(http.MethodGet, f.root+"/_fake/devmgr", nil)
	req.Header.Set("X-API-KEY", apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var out []map[string]any
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

func portForward(t *testing.T) *fakeAPI {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "kubectl", "--context", kubeContext, "-n", namespace,
		"port-forward", "svc/fake-unifi", ":8080")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`Forwarding from 127\.0\.0\.1:(\d+)`)
	portCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			if m := re.FindStringSubmatch(sc.Text()); m != nil {
				portCh <- m[1]
			}
		}
	}()
	select {
	case port := <-portCh:
		return &fakeAPI{root: "http://127.0.0.1:" + port,
			base: "http://127.0.0.1:" + port + "/proxy/network/api/s/default/rest/", stop: func() {
			cancel()
			_ = cmd.Wait()
		}}
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("kubectl port-forward did not start")
		return nil
	}
}

func (f *fakeAPI) do(method, path string, body any) ([]map[string]any, error) {
	var rdr io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rdr = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, f.base+path, rdr)
	req.Header.Set("X-API-KEY", apiKey)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	var env struct {
		Meta struct{ RC, Msg string }
		Data []map[string]any
	}
	if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
		return nil, err
	}
	if env.Meta.RC != "ok" {
		return nil, fmt.Errorf("%s %s: %s", method, path, env.Meta.Msg)
	}
	return env.Data, nil
}

// wireGuardPeers lists the peers of WireGuard server network id (v2 API, bare JSON).
func (f *fakeAPI) wireGuardPeers(id string) ([]map[string]any, error) {
	req, _ := http.NewRequest(http.MethodGet, f.root+"/proxy/network/v2/api/site/default/wireguard/"+id+"/users", nil)
	req.Header.Set("X-API-KEY", apiKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("listing peers of %s: %s", id, resp.Status)
	}
	var out []map[string]any
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

func (f *fakeAPI) byName(collection, name string) ([]map[string]any, error) {
	all, err := f.do(http.MethodGet, collection, nil)
	if err != nil {
		return nil, err
	}
	var out []map[string]any
	for _, o := range all {
		if o["name"] == name {
			out = append(out, o)
		}
	}
	return out, nil
}

func (f *fakeAPI) one(collection, name string) (map[string]any, error) {
	objs, err := f.byName(collection, name)
	if err != nil {
		return nil, err
	}
	if len(objs) != 1 {
		return nil, fmt.Errorf("expected one %s named %q, found %d", collection, name, len(objs))
	}
	return objs[0], nil
}

const fakeManifest = `
apiVersion: v1
kind: Secret
metadata: {name: fake-unifi}
stringData: {api-key: %[2]s, username: %[3]s, password: %[4]s}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: fake-unifi}
spec:
  selector: {matchLabels: {app: fake-unifi}}
  template:
    metadata: {labels: {app: fake-unifi}}
    spec:
      containers:
      - name: fake-unifi
        image: %[1]s
        imagePullPolicy: IfNotPresent
        args: [--demo]
        env:
        - name: FAKE_UNIFI_API_KEY
          valueFrom: {secretKeyRef: {name: fake-unifi, key: api-key}}
        - name: FAKE_UNIFI_USERNAME
          valueFrom: {secretKeyRef: {name: fake-unifi, key: username}}
        - name: FAKE_UNIFI_PASSWORD
          valueFrom: {secretKeyRef: {name: fake-unifi, key: password}}
        ports: [{containerPort: 8080, name: http}]
        readinessProbe: {httpGet: {path: /healthz, port: http}, periodSeconds: 2}
---
apiVersion: v1
kind: Service
metadata: {name: fake-unifi}
spec:
  selector: {app: fake-unifi}
  ports: [{port: 8080, targetPort: http, name: http}]
`

func TestMain(m *testing.M) {
	if kubeContext == "" || operatorImage == "" || fakeImage == "" {
		fmt.Fprintln(os.Stderr, "E2E_CONTEXT, E2E_OPERATOR_IMAGE and E2E_FAKE_IMAGE must be set (use hack/e2e.sh)")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

func splitImage(img string) (repo, tag string) {
	i := strings.LastIndex(img, ":")
	if i < 0 || strings.Contains(img[i:], "/") {
		return img, "latest"
	}
	return img[:i], img[i+1:]
}

func TestOperator(t *testing.T) {
	// --- install ---
	if out, err := tryRun("", "kubectl", "--context", kubeContext, "create", "namespace", namespace); err != nil &&
		!strings.Contains(out, "AlreadyExists") {
		t.Fatalf("create namespace: %v\n%s", err, out)
	}
	if os.Getenv("E2E_KEEP") != "1" {
		t.Cleanup(func() {
			_, _ = tryRun("", "kubectl", "--context", kubeContext, "-n", namespace, "delete",
				"wireguardpeers", "--all", "--wait=true", "--timeout=60s")
			_, _ = tryRun("", "kubectl", "--context", kubeContext, "-n", namespace, "delete",
				"devices,portforwards,wirelessnetworks,networks,unifiobjects,unificontrollers", "--all", "--wait=true", "--timeout=60s")
			_, _ = tryRun("", "helm", "--kube-context", kubeContext, "-n", namespace, "uninstall", "unifi-operator", "--wait")
			_, _ = tryRun("", "kubectl", "--context", kubeContext, "delete", "namespace", namespace, "--wait=false")
		})
	}
	apply(t, fmt.Sprintf(fakeManifest, fakeImage, apiKey, username, password))

	repo, tag := splitImage(operatorImage)
	run(t, "", "helm", "--kube-context", kubeContext, "-n", namespace, "upgrade", "--install", "unifi-operator",
		"../../charts/unifi-operator", "--wait", "--timeout", "3m",
		"--set", "image.repository="+repo, "--set", "image.tag="+tag, "--set", "image.pullPolicy=IfNotPresent",
		"--set", "logLevel=debug",
		"--set", "unifiController.enabled=true",
		"--set", "unifiController.url=http://fake-unifi:8080",
		"--set", "unifiController.auth=credentials",
		"--set", "unifiController.username="+username,
		"--set", "unifiController.password="+password,
		"--set", "unifiController.syncInterval=10s",
		"--set", "unifiController.observeInterval=5s",
	)
	kubectl(t, "rollout", "status", "deploy/fake-unifi", "--timeout=2m")

	api := portForward(t)
	defer api.stop()

	t.Run("controller connects", func(t *testing.T) {
		waitReady(t, "unificontroller", "home")
		if v, _ := jsonpath("unificontroller", "home", "{.status.version}"); v != "9.5.21" {
			t.Fatalf("version = %q", v)
		}
	})

	t.Run("API key auth also connects", func(t *testing.T) {
		apply(t, `
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: UnifiController
metadata: {name: home-apikey}
spec:
  url: http://fake-unifi:8080
  apiKeySecretRef: {name: fake-unifi, key: api-key}
`)
		waitReady(t, "unificontroller", "home-apikey")
	})

	t.Run("network, wifi and port forward are created", func(t *testing.T) {
		apply(t, `
apiVersion: v1
kind: Secret
metadata: {name: iot-wifi}
stringData: {passphrase: correct-horse}
---
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: Network
metadata: {name: iot}
spec:
  controllerRef: {name: home}
  name: IoT
  vlan: 20
  subnet: 192.168.20.1/24
---
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: WirelessNetwork
metadata: {name: iot}
spec:
  controllerRef: {name: home}
  name: Things
  wpaMode: wpa2-wpa3
  passphraseSecretRef: {name: iot-wifi, key: passphrase}
  networkRef: {name: iot}
---
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: PortForward
metadata: {name: https}
spec:
  controllerRef: {name: home}
  protocol: tcp
  wanPort: "443"
  forwardIP: 192.168.1.50
`)
		waitReady(t, "network", "iot")
		waitReady(t, "wirelessnetwork", "iot")
		waitReady(t, "portforward", "https")

		netID, _ := jsonpath("network", "iot", "{.status.id}")
		net, err := api.one("networkconf", "IoT")
		if err != nil || net["_id"] != netID || net["dhcpd_start"] != "192.168.20.6" {
			t.Fatalf("network: %v %v", net, err)
		}
		wlan, err := api.one("wlanconf", "Things")
		if err != nil || wlan["networkconf_id"] != netID || wlan["x_passphrase"] != "correct-horse" {
			t.Fatalf("wlan: %v %v", wlan, err)
		}
		pf, err := api.one("portforward", "https")
		if err != nil || pf["fwd_port"] != "443" || pf["proto"] != "tcp" {
			t.Fatalf("port forward: %v %v", pf, err)
		}
	})

	t.Run("drift made outside Kubernetes is reverted", func(t *testing.T) {
		pf, err := api.one("portforward", "https")
		if err != nil {
			t.Fatal(err)
		}
		pf["fwd"] = "10.9.9.9"
		if _, err := api.do(http.MethodPut, "portforward/"+pf["_id"].(string), pf); err != nil {
			t.Fatal(err)
		}
		eventually(t, time.Minute, "drift to be reverted", func() error {
			pf, err := api.one("portforward", "https")
			if err != nil {
				return err
			}
			if pf["fwd"] != "192.168.1.50" {
				return fmt.Errorf("fwd is still %v", pf["fwd"])
			}
			return nil
		})
	})

	t.Run("spec changes and secret rotation are pushed", func(t *testing.T) {
		kubectl(t, "patch", "portforward", "https", "--type=merge", "-p", `{"spec":{"forwardPort":"8443"}}`)
		kubectl(t, "patch", "secret", "iot-wifi", "--type=merge", "-p", `{"stringData":{"passphrase":"battery-staple"}}`)
		eventually(t, time.Minute, "changes to reach UniFi", func() error {
			pf, err := api.one("portforward", "https")
			if err != nil {
				return err
			}
			wlan, err := api.one("wlanconf", "Things")
			if err != nil {
				return err
			}
			if pf["fwd_port"] != "8443" || wlan["x_passphrase"] != "battery-staple" {
				return fmt.Errorf("fwd_port=%v passphrase=%v", pf["fwd_port"], wlan["x_passphrase"])
			}
			return nil
		})
	})

	t.Run("existing objects are adopted by name", func(t *testing.T) {
		if _, err := api.do(http.MethodPost, "portforward", map[string]any{
			"name": "legacy", "fwd": "10.0.0.5", "dst_port": "2222", "fwd_port": "22", "proto": "tcp", "custom": "kept",
		}); err != nil {
			t.Fatal(err)
		}
		apply(t, `
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: PortForward
metadata: {name: legacy}
spec:
  controllerRef: {name: home}
  protocol: tcp
  wanPort: "2222"
  forwardIP: 10.0.0.6
  forwardPort: "22"
  deletionPolicy: Orphan
`)
		waitReady(t, "portforward", "legacy")
		if a, _ := jsonpath("portforward", "legacy", "{.status.adopted}"); a != "true" {
			t.Fatalf("status.adopted = %q", a)
		}
		pf, err := api.one("portforward", "legacy")
		if err != nil || pf["fwd"] != "10.0.0.6" || pf["custom"] != "kept" {
			t.Fatalf("adopted object: %v %v", pf, err)
		}
	})

	t.Run("observe mode reports drift without writing", func(t *testing.T) {
		if _, err := api.do(http.MethodPost, "portforward", map[string]any{
			"name": "watched", "fwd": "10.0.0.7", "dst_port": "8080", "fwd_port": "8080", "proto": "tcp",
		}); err != nil {
			t.Fatal(err)
		}
		apply(t, `
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: PortForward
metadata: {name: watched}
spec:
  controllerRef: {name: home}
  mode: Observe
  protocol: tcp
  wanPort: "8080"
  forwardIP: 10.0.0.8
`)
		eventually(t, time.Minute, "drift to be reported", func() error {
			r, _ := jsonpath("portforward", "watched", `{.status.conditions[?(@.type=="Ready")].reason}`)
			p, _ := jsonpath("portforward", "watched", "{.status.pendingChanges}")
			if r != "DriftDetected" || !strings.Contains(p, "fwd") {
				return fmt.Errorf("reason=%q pending=%q", r, p)
			}
			return nil
		})
		pf, err := api.one("portforward", "watched")
		if err != nil || pf["fwd"] != "10.0.0.7" {
			t.Fatalf("observe mode must not write: %v %v", pf, err)
		}
		kubectl(t, "delete", "portforward", "watched", "--timeout=60s")
		if _, err := api.one("portforward", "watched"); err != nil {
			t.Fatalf("deleting an observed resource must leave the UniFi object: %v", err)
		}
	})

	t.Run("live state is observed and device actions are carried out", func(t *testing.T) {
		apply(t, `
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: Device
metadata: {name: switch}
spec:
  controllerRef: {name: home}
  mac: "f4:e2:c6:00:00:02"
  mode: Observe
`)
		eventually(t, time.Minute, "live state", func() error {
			state, _ := jsonpath("device", "switch", "{.status.observed.state}")
			poe, _ := jsonpath("device", "switch", "{.status.observed.ports[0].poe.mode}")
			wan, _ := jsonpath("unificontroller", "home", "{.status.site.wan.ip}")
			if state != "Connected" || poe != "auto" || wan != "203.0.113.7" {
				return fmt.Errorf("state=%q poe=%q wan=%q", state, poe, wan)
			}
			return nil
		})
		kubectl(t, "annotate", "device", "switch", "--overwrite",
			"unifi.imaustink.github.io/power-cycle-port.1=2026-12-02T10:00:00Z",
			"unifi.imaustink.github.io/power-cycle-port.2=2026-12-02T10:00:00Z")
		eventually(t, time.Minute, "actions to be recorded", func() error {
			ok, _ := jsonpath("device", "switch", `{.status.actions[?(@.name=="power-cycle-port.1")].result}`)
			off, _ := jsonpath("device", "switch", `{.status.actions[?(@.name=="power-cycle-port.2")].result}`)
			if ok != "Succeeded" || off != "Failed" {
				return fmt.Errorf("port 1 %q, port 2 %q", ok, off)
			}
			return nil
		})
		cmds, err := api.devmgr()
		if err != nil || len(cmds) != 1 || cmds[0]["cmd"] != "power-cycle" || cmds[0]["port_idx"] != float64(1) {
			t.Fatalf("devmgr commands: %v %v", cmds, err)
		}
		if ev := kubectl(t, "get", "events", "--field-selector", "reason=ActionSucceeded"); !strings.Contains(ev, "power-cycle-port.1") {
			t.Fatalf("no ActionSucceeded event:\n%s", ev)
		}
	})

	t.Run("spec.firmware upgrades once to the offered version", func(t *testing.T) {
		apply(t, `
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: Device
metadata: {name: switch}
spec:
  controllerRef: {name: home}
  mac: "f4:e2:c6:00:00:02"
  mode: Manage
  firmware: {version: "7.1.26"}
`)
		eventually(t, time.Minute, "the firmware to be up to date", func() error {
			r, _ := jsonpath("device", "switch", `{.status.conditions[?(@.type=="Firmware")].reason}`)
			a, _ := jsonpath("device", "switch", `{.status.actions[?(@.name=="firmware")].request}`)
			if r != "UpToDate" || a != "7.1.26" {
				return fmt.Errorf("Firmware reason %q, firmware request %q", r, a)
			}
			return nil
		})
		cmds, err := api.devmgr()
		n := 0
		for _, c := range cmds {
			if c["cmd"] == "upgrade" {
				n++
			}
		}
		if err != nil || n != 1 {
			t.Fatalf("expected one upgrade, devmgr commands: %v %v", cmds, err)
		}
		if ev := kubectl(t, "get", "events", "--field-selector", "reason=FirmwareUpgrade"); !strings.Contains(ev, "7.1.26") {
			t.Fatalf("no FirmwareUpgrade event:\n%s", ev)
		}
	})

	t.Run("unifi-export runs from the operator image", func(t *testing.T) {
		// A plain pod, read with kubectl logs once it has finished. kubectl run -i
		// --rm attaches after the container starts, and lost all of the output
		// when the export finished first (seen once in CI, 2026-12-05).
		kubectl(t, "run", "unifi-export", "--image="+operatorImage, "--image-pull-policy=IfNotPresent",
			"--restart=Never", "--env=UNIFI_API_KEY="+apiKey, "--command", "--",
			"/unifi-export", "--url", "http://fake-unifi:8080", "--namespace", namespace)
		t.Cleanup(func() {
			_, _ = tryRun("", "kubectl", "--context", kubeContext, "-n", namespace,
				"delete", "pod", "unifi-export", "--ignore-not-found", "--wait=false")
		})
		var phase string
		eventually(t, 2*time.Minute, "unifi-export to finish", func() error {
			phase, _ = jsonpath("pod", "unifi-export", "{.status.phase}")
			if phase != "Succeeded" && phase != "Failed" {
				return fmt.Errorf("phase %q", phase)
			}
			return nil
		})
		out := kubectl(t, "logs", "unifi-export")
		if phase != "Succeeded" {
			t.Fatalf("unifi-export: pod %s\n%s", phase, out)
		}
		for _, want := range []string{"kind: PortForward", "name: legacy", "mode: Observe",
			"deletionPolicy: Orphan", "kind: Network", "name: IoT"} {
			if !strings.Contains(out, want) {
				t.Errorf("export output is missing %q:\n%s", want, out)
			}
		}
	})

	t.Run("a WireGuard peer is added to a server declared as a UnifiObject", func(t *testing.T) {
		apply(t, `
apiVersion: v1
kind: Secret
metadata: {name: wireguard}
stringData:
  server-key: aGVsbG8taGVsbG8taGVsbG8taGVsbG8taGVsbG8taGU=
  laptop-psk: cHNrLXBzay1wc2stcHNrLXBzay1wc2stcHNrLXBzay0=
---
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
    x_wireguard_private_key: {name: wireguard, key: server-key}
---
apiVersion: unifi.imaustink.github.io/v1alpha1
kind: WireGuardPeer
metadata: {name: laptop}
spec:
  controllerRef: {name: home}
  serverRef: {name: wireguard}
  interfaceIP: 192.168.3.2
  publicKey: bGFwdG9wLWxhcHRvcC1sYXB0b3AtbGFwdG9wLWxhcHQ=
  allowedIPs: [10.10.0.0/24]
  presharedKeySecretRef: {name: wireguard, key: laptop-psk}
`)
		var server string
		eventually(t, time.Minute, "the peer to be created", func() error {
			if r, _ := jsonpath("wireguardpeer", "laptop", `{.status.conditions[?(@.type=="Ready")].reason}`); r != "Synced" {
				return fmt.Errorf("WireGuardPeer Ready reason %q", r)
			}
			server, _ = jsonpath("unifiobject", "wireguard", "{.status.id}")
			peers, err := api.wireGuardPeers(server)
			if err != nil || len(peers) != 1 {
				return fmt.Errorf("peers of %s: %v %v", server, peers, err)
			}
			p := peers[0]
			if p["name"] != "laptop" || p["interface_ip"] != "192.168.3.2" ||
				p["preshared_key"] != "cHNrLXBzay1wc2stcHNrLXBzay1wc2stcHNrLXBzay0=" {
				return fmt.Errorf("peer: %v", p)
			}
			return nil
		})
		kubectl(t, "delete", "wireguardpeer", "laptop", "--timeout=60s")
		if peers, err := api.wireGuardPeers(server); err != nil || len(peers) != 0 {
			t.Fatalf("the peer should be deleted from UniFi: %v %v", peers, err)
		}
	})

	t.Run("deletion honours deletionPolicy", func(t *testing.T) {
		kubectl(t, "delete", "portforward", "https", "legacy", "--timeout=60s")
		if objs, err := api.byName("portforward", "https"); err != nil || len(objs) != 0 {
			t.Fatalf("https should be deleted from UniFi: %v %v", objs, err)
		}
		if _, err := api.one("portforward", "legacy"); err != nil {
			t.Fatalf("legacy (Orphan) should remain in UniFi: %v", err)
		}
	})

	t.Run("operator logs are clean", func(t *testing.T) {
		logs := kubectl(t, "logs", "deploy/unifi-operator", "--tail=-1")
		for _, bad := range []string{"panic", "runtime error"} {
			if strings.Contains(logs, bad) {
				t.Errorf("operator logs contain %q", bad)
			}
		}
		if t.Failed() {
			t.Log(logs)
		}
	})
}
