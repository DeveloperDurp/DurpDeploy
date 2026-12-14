package chart_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMetricsChartDefaultsDisabled(t *testing.T) {
	for _, resource := range renderChart(t, "") {
		if resource.Kind == "ServiceMonitor" {
			t.Fatal("ServiceMonitor must not render by default")
		}
		if resource.Kind == "Service" {
			for _, port := range resource.Spec.Ports {
				if port.Name == "metrics" {
					t.Fatal("metrics service port must not render by default")
				}
			}
		}
		if resource.Kind == "Deployment" {
			for _, c := range resource.Spec.Template.Spec.Containers {
				for _, port := range c.Ports {
					if port.Name == "metrics" {
						t.Fatal(
							"metrics container port must not render by default",
						)
					}
				}
				for _, env := range c.Env {
					if env.Name == "DURPDEPLOY_METRICS_LISTEN_ADDR" {
						t.Fatal(
							"DURPDEPLOY_METRICS_LISTEN_ADDR must not render by default",
						)
					}
				}
			}
		}
	}
}

func TestMetricsChartPortOnlyOverrideAndExternalServiceIsolation(t *testing.T) {
	for _, svcType := range []string{"ClusterIP", "NodePort", "LoadBalancer"} {
		t.Run(svcType, func(t *testing.T) {
			values := "service:\n  type: " + svcType + "\n" +
				"metrics:\n" +
				"  enabled: true\n" +
				"  port: 9102\n" +
				"  serviceMonitor:\n" +
				"    enabled: true\n" +
				"    interval: 15s\n" +
				"    scrapeTimeout: 5s\n"
			var hasMainSvc, hasMetricsSvc, hasContainer, hasEnv, hasMonitor bool
			for _, resource := range renderChart(t, values) {
				switch resource.Kind {
				case "Service":
					if resource.Metadata.Labels["app.kubernetes.io/component"] == "metrics" {
						if resource.Spec.Type != "ClusterIP" {
							t.Fatalf(
								"metrics Service type = %q, want ClusterIP",
								resource.Spec.Type,
							)
						}
						for _, port := range resource.Spec.Ports {
							if port.Name == "metrics" &&
								port.Port == 9102 &&
								port.TargetPort == "metrics" {
								hasMetricsSvc = true
							}
						}
					} else {
						hasMainSvc = true
						if len(resource.Spec.Ports) != 2 {
							t.Fatalf(
								"main %s Service port count = %d, want 2 (http, agent)",
								svcType,
								len(resource.Spec.Ports),
							)
						}
						for _, port := range resource.Spec.Ports {
							if port.Name == "metrics" ||
								port.Port == 9102 ||
								port.TargetPort == "metrics" ||
								port.TargetPort == "9102" {
								t.Fatalf(
									"main %s Service must not expose metrics port: %+v",
									svcType,
									port,
								)
							}
						}
					}
				case "Deployment":
					for _, c := range resource.Spec.Template.Spec.Containers {
						for _, port := range c.Ports {
							if port.Name == "metrics" && port.Port == 9102 {
								hasContainer = true
							}
						}
						for _, env := range c.Env {
							if env.Name == "DURPDEPLOY_METRICS_LISTEN_ADDR" &&
								env.Value == "0.0.0.0:9102" {
								hasEnv = true
							}
						}
					}
				case "ServiceMonitor":
					hasMonitor = true
				}
			}
			if !hasMainSvc || !hasMetricsSvc || !hasContainer || !hasEnv ||
				!hasMonitor {
				t.Fatalf(
					"mainSvc=%v metricsSvc=%v container=%v env=%v serviceMonitor=%v",
					hasMainSvc,
					hasMetricsSvc,
					hasContainer,
					hasEnv,
					hasMonitor,
				)
			}
		})
	}
}

func TestMetricsChartRejectsPortCollisionsAndMismatchedListenAddress(
	t *testing.T,
) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("Helm is required for chart validation tests")
	}
	cases := []struct {
		name    string
		values  string
		wantErr string
	}{
		{
			name: "overlaps_http_target_port",
			values: "metrics:\n" +
				"  enabled: true\n" +
				"  port: 8080\n",
			wantErr: "must not overlap",
		},
		{
			name: "overlaps_agent_port",
			values: "metrics:\n" +
				"  enabled: true\n" +
				"  port: 23187\n",
			wantErr: "must not overlap",
		},
		{
			name: "overlaps_agent_listen_address_port",
			values: "agent:\n" +
				"  listenAddress: 0.0.0.0:9090\n" +
				"metrics:\n" +
				"  enabled: true\n" +
				"  port: 9090\n",
			wantErr: "must not overlap",
		},
		{
			name: "listen_address_port_mismatch",
			values: "metrics:\n" +
				"  enabled: true\n" +
				"  port: 9090\n" +
				"  listenAddress: 0.0.0.0:9102\n",
			wantErr: "must match metrics.port",
		},
		{
			name: "listen_address_targets_agent_port",
			values: "metrics:\n" +
				"  enabled: true\n" +
				"  port: 9090\n" +
				"  listenAddress: 0.0.0.0:23187\n",
			wantErr: "must match metrics.port",
		},
		{
			name: "listen_address_missing_port",
			values: "metrics:\n" +
				"  enabled: true\n" +
				"  port: 9090\n" +
				"  listenAddress: 127.0.0.1\n",
			wantErr: "must include a numeric port",
		},
		{
			name: "port_zero_invalid",
			values: "metrics:\n" +
				"  enabled: true\n" +
				"  port: 0\n",
			wantErr: "between 1 and 65535",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "values.yaml")
			if err := os.WriteFile(path, []byte(tc.values), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("helm", "template", "metrics-check", ".",
				"--namespace", "default", "-f", path)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("expected helm template failure for %s", tc.name)
			}
			if !strings.Contains(string(out), tc.wantErr) {
				t.Fatalf(
					"helm error = %q, want substring %q",
					string(out),
					tc.wantErr,
				)
			}
		})
	}
}
