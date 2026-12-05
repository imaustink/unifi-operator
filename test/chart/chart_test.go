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
				"image: ghcr.io/imaustink/unifi-operator:0.10.0", "aggregate-to-edit"},
			notWant: []string{"kind: UnifiController", "kind: Service\n", "--metrics-bind-address"},
		},
		{
			name: "metrics and api key",
			args: []string{"--set", "metrics.enabled=true", "--set", "metrics.serviceMonitor.enabled=true",
				"--set", "unifiController.enabled=true", "--set", "unifiController.auth=apiKey",
				"--set", "unifiController.apiKey=s3cret", "--set", "image.tag=dev"},
			want: []string{"kind: ServiceMonitor", "--metrics-bind-address=:8443", "tokenreviews",
				"kind: UnifiController", `api-key: "s3cret"`, "name: home-unifi-auth", "apiKeySecretRef:",
				"unifi-operator:dev"},
			notWant: []string{"credentialsSecretRef:"},
		},
		{
			name: "credentials (default auth)",
			args: []string{"--set", "unifiController.enabled=true",
				"--set", "unifiController.username=operator", "--set", "unifiController.password=pw"},
			want: []string{"credentialsSecretRef:", `username: "operator"`, `password: "pw"`,
				"usernameKey: username", "passwordKey: password"},
			notWant: []string{"apiKeySecretRef:"},
		},
		{
			name:    "existing secret",
			args:    []string{"--set", "unifiController.enabled=true", "--set", "unifiController.existingSecret=mine"},
			want:    []string{"kind: UnifiController", "credentialsSecretRef:", "name: mine"},
			notWant: []string{"kind: Secret"},
		},
		{
			name: "backups",
			args: []string{"--set", "backup.enabled=true", "--set", "backup.existingSecret=unifi-login",
				"--set", "backup.persistence.storageClass=longhorn", "--set", "backup.timeZone=America/Los_Angeles"},
			want: []string{"kind: CronJob", "- /unifi-backup", "--insecure", "--keep=30", "name: unifi-login",
				"kind: PersistentVolumeClaim", "storageClassName: longhorn", "helm.sh/resource-policy: keep",
				"claimName: t-unifi-operator-backups", `timeZone: "America/Los_Angeles"`},
		},
		{
			name: "backups on an existing claim",
			args: []string{"--set", "backup.enabled=true", "--set", "backup.existingSecret=s",
				"--set", "backup.persistence.existingClaim=mine"},
			want:    []string{"claimName: mine"},
			notWant: []string{"kind: PersistentVolumeClaim"},
		},
		{
			name: "backups with claim labels",
			args: []string{"--set", "backup.enabled=true", "--set", "backup.existingSecret=s",
				"--set", "backup.persistence.labels.recurring-job-group\\.longhorn\\.io/r2-backup=enabled"},
			want: []string{"kind: PersistentVolumeClaim", "recurring-job-group.longhorn.io/r2-backup: enabled"},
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

func TestControllerWithoutSecretFails(t *testing.T) {
	cases := map[string][]string{
		"requires unifiController.username": {"--set", "unifiController.enabled=true"},
		"requires unifiController.apiKey": {"--set", "unifiController.enabled=true",
			"--set", "unifiController.auth=apiKey"},
		"must be credentials or apiKey": {"--set", "unifiController.enabled=true",
			"--set", "unifiController.auth=token"},
		"backup.enabled requires backup.existingSecret": {"--set", "backup.enabled=true"},
	}
	for want, args := range cases {
		out, err := helmTemplate(t, args...)
		if err == nil || !strings.Contains(out, want) {
			t.Errorf("expected failure containing %q, got err=%v\n%s", want, err, out)
		}
	}
}
