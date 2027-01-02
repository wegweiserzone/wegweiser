package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wegweiserzone/wegweiser/internal/config"
)

// What is changed is read back as it was set, and what is not, comments
// included, is still there.
func TestSetChangesOnlyWhatItIsTold(t *testing.T) {
	t.Parallel()
	example, err := os.ReadFile("../../docs/wegweiser.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	secret := "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

	for name, raw := range map[string]string{
		"the example":       string(example),
		"no file":           "",
		"an empty section":  "# mine\ndns:\nlog:\n  level: debug # loud\n",
		"only comments":     "# mine\n\n  # and more",
		"a marker as well":  "---\n# mine\n",
		"a cluster already": "cluster:\n  id: ns9\n  listen: \":9054\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			out, err := config.Set([]byte(raw), []config.Setting{
				{Path: "dns.listen", Value: "192.0.2.1:53"},
				{Path: "database.path", Value: "/var/lib/wegweiser/wegweiser.db"},
				{Path: "cluster.advertise", Value: "192.0.2.1:8054"},
				{Path: "cluster.secret", Value: secret},
			})
			if err != nil {
				t.Fatal(err)
			}
			for line := range strings.Lines(raw) {
				if i := strings.Index(line, "#"); i >= 0 && !strings.Contains(string(out), strings.TrimSpace(line[i:])) {
					t.Errorf("the comment %q is gone", strings.TrimSpace(line[i:]))
				}
			}
			if was, is := strings.Count(raw, "\n\n"), strings.Count(string(out), "\n\n"); is < was {
				t.Errorf("%d empty lines of %d are left in\n%s", is, was, out)
			}

			path := filepath.Join(t.TempDir(), "config.yaml")
			if werr := os.WriteFile(path, out, 0o600); werr != nil {
				t.Fatal(werr)
			}
			cfg, err := config.Load(path, config.Flags{})
			if err != nil {
				t.Fatalf("%v in\n%s", err, out)
			}
			if cfg.DNSListen.Value != "192.0.2.1:53" || cfg.Cluster == nil || cfg.Cluster.Advertise.Value != "192.0.2.1:8054" {
				t.Errorf("read back %+v from\n%s", cfg, out)
			}
			if strings.Contains(raw, "level: debug") && cfg.LogLevel.Value != "debug" {
				t.Errorf("the log level is %q now", cfg.LogLevel.Value)
			}
			if strings.Contains(raw, "ns9") && (cfg.Cluster.ID.Value != "ns9" || cfg.Cluster.Listen.Value != ":9054") {
				t.Errorf("the cluster section is %+v now", cfg.Cluster)
			}
		})
	}
}
