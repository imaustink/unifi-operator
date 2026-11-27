// Package chart checks that the Helm chart stays in sync with the generated
// manifests and renders for the supported value combinations.
package chart

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const chartDir = "../../charts/unifi-operator"

func TestGeneratedFilesInSync(t *testing.T) {
	pairs := map[string]string{"../../config/rbac/role.yaml": filepath.Join(chartDir, "files/role.yaml")}
	crds, err := filepath.Glob("../../config/crd/bases/*.yaml")
	if err != nil || len(crds) == 0 {
		t.Fatalf("no CRDs found: %v", err)
	}
	for _, src := range crds {
		pairs[src] = filepath.Join(chartDir, "crds", filepath.Base(src))
	}
	chartCRDs, _ := filepath.Glob(filepath.Join(chartDir, "crds/*.yaml"))
	if len(chartCRDs) != len(crds) {
		t.Errorf("chart has %d CRDs, config/crd/bases has %d", len(chartCRDs), len(crds))
	}
	for src, dst := range pairs {
		a, errA := os.ReadFile(src)
		b, errB := os.ReadFile(dst)
		if errA != nil || errB != nil || !bytes.Equal(a, b) {
			t.Errorf("%s is out of date with %s; run `make helm-sync`", dst, src)
		}
	}
}

func helmTemplate(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	base := []string{"template", "t", chartDir, "--namespace", "unifi"}
	out, err := exec.Command("helm", append(base, args...)...).CombinedOutput()
	return string(out), err
}

func TestRender(t *testing.T) {
	cases := []struct {
		name    string
		args    []string
		want    []string
		notWant []string
	}{
		{
			name: "defaults",
			want: []string{"kind: Deployment", "--leader-elect",
				"image: ghcr.io/imaustink/unifi-operator:0.1.0", "aggregate-to-edit"},
			notWant: []string{"kind: UnifiController", "kind: Service\n", "--metrics-bind-address"},
		},
		{
			name: "metrics and controller",
			args: []string{"--set", "metrics.enabled=true", "--set", "metrics.serviceMonitor.enabled=true",
				"--set", "unifiController.enabled=true", "--set", "unifiController.apiKey=s3cret", "--set", "image.tag=dev"},
			want: []string{"kind: ServiceMonitor", "--metrics-bind-address=:8443", "tokenreviews",
				"kind: UnifiController", `api-key: "s3cret"`, "name: home-api-key", "unifi-operator:dev"},
		},
		{
			name:    "existing secret",
			args:    []string{"--set", "unifiController.enabled=true", "--set", "unifiController.existingSecret=mine"},
			want:    []string{"kind: UnifiController", "name: mine"},
			notWant: []string{"kind: Secret"},
		},
		{
			name:    "no leader election",
			args:    []string{"--set", "leaderElection.enabled=false", "--set", "rbac.aggregateToDefaultRoles=false"},
			notWant: []string{"--leader-elect", "kind: Role\n", "aggregate-to-edit"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := helmTemplate(t, tc.args...)
			if err != nil {
				t.Fatalf("helm template: %v\n%s", err, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("rendered chart is missing %q", w)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(out, w) {
					t.Errorf("rendered chart unexpectedly contains %q", w)
				}
			}
		})
	}
}

func TestControllerWithoutKeyFails(t *testing.T) {
	out, err := helmTemplate(t, "--set", "unifiController.enabled=true")
	if err == nil || !strings.Contains(out, "requires unifiController.apiKey") {
		t.Fatalf("expected a helpful failure, got err=%v\n%s", err, out)
	}
}
