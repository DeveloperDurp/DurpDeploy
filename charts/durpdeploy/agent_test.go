package chart_test

import "testing"

func TestAgentListenerPorts(t *testing.T) {
	for _, fixture := range []struct {
		name, values, address, endpoint string
		port                            int
	}{
		{
			"default",
			"",
			"0.0.0.0:23187",
			"https://connection-durpdeploy.default.svc:23187",
			23187,
		},
		{
			"port_only_derives_listen_address",
			"agent:\n  port: 24443\n",
			"0.0.0.0:24443",
			"https://connection-durpdeploy.default.svc:24443",
			24443,
		},
		{
			"override_matching_ipv4_and_public_url",
			"agent:\n  port: 24443\n" +
				"  listenAddress: 0.0.0.0:24443\n" +
				"  publicURL: https://agents.example.test:25443\n",
			"0.0.0.0:24443",
			"https://agents.example.test:25443",
			24443,
		},
		{
			"override_matching_ipv6",
			"agent:\n  port: 24443\n  listenAddress: '[::]:24443'\n",
			"[::]:24443",
			"https://connection-durpdeploy.default.svc:24443",
			24443,
		},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			var checks agentListenerChecks
			for _, resource := range renderChart(t, fixture.values) {
				switch resource.Kind {
				case "Service":
					checks.checkService(resource, fixture.port)
				case "Deployment":
					checks.checkDeployment(
						resource,
						fixture.port,
						fixture.address,
						fixture.endpoint,
					)
				}
			}
			if !checks.service || !checks.container || !checks.address ||
				!checks.endpoint {
				t.Fatalf(
					"service=%v container=%v address=%v endpoint=%v",
					checks.service,
					checks.container,
					checks.address,
					checks.endpoint,
				)
			}
		})
	}
}

func TestAgentListenerRejectsPortDriftAndInvalidValues(t *testing.T) {
	cases := []struct {
		name, values, wantErr string
	}{
		{
			"mismatched_port_and_listen_address",
			"agent:\n  port: 24443\n  listenAddress: 0.0.0.0:23187\n",
			"agent.listenAddress port (23187) must match agent.port (24443)",
		},
		{
			"listen_address_mismatches_default_port",
			"agent:\n  listenAddress: 0.0.0.0:24443\n",
			"agent.listenAddress port (24443) must match agent.port (23187)",
		},
		{
			"listen_address_missing_port",
			"agent:\n  listenAddress: 127.0.0.1\n",
			"must include a numeric port matching agent.port",
		},
		{
			"listen_address_leading_zero_octal_trap",
			"agent:\n  port: 4096\n  listenAddress: 0.0.0.0:010000\n",
			"canonical base-10 port without leading zeros",
		},
		{
			"listen_address_leading_zero_same_decimal",
			"agent:\n  port: 23187\n  listenAddress: 0.0.0.0:023187\n",
			"canonical base-10 port without leading zeros",
		},
		{
			"port_string_leading_zero",
			"agent:\n  port: \"010000\"\n",
			"agent.port must be between 1 and 65535",
		},
		{
			"extra_env_cannot_override_listen_addr",
			"agent:\n  port: 24443\nextraEnv:\n" +
				"  - name: DURPDEPLOY_AGENT_LISTEN_ADDR\n" +
				"    value: 0.0.0.0:23187\n",
			"extraEnv must not set DURPDEPLOY_AGENT_LISTEN_ADDR",
		},
		{
			"port_zero_invalid",
			"agent:\n  port: 0\n",
			"agent.port must be between 1 and 65535",
		},
		{
			"port_above_max_invalid",
			"agent:\n  port: 65536\n",
			"agent.port must be between 1 and 65535",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			renderChartExpectError(t, tc.values, tc.wantErr)
		})
	}
}

type agentListenerChecks struct {
	service, container, address, endpoint bool
}

func (checks *agentListenerChecks) checkService(
	resource chartResource,
	wantPort int,
) {
	for _, port := range resource.Spec.Ports {
		if port.Name == "agent" {
			checks.service = port.Port == wantPort && port.TargetPort == "agent"
		}
	}
}

func (checks *agentListenerChecks) checkDeployment(
	resource chartResource,
	wantPort int,
	wantAddress, wantEndpoint string,
) {
	for _, item := range resource.Spec.Template.Spec.Containers {
		for _, port := range item.Ports {
			if port.Name == "agent" {
				checks.container = port.Port == wantPort
			}
		}
		for _, env := range item.Env {
			switch env.Name {
			case "DURPDEPLOY_AGENT_LISTEN_ADDR":
				checks.address = env.Value == wantAddress
			case "DURPDEPLOY_AGENT_PUBLIC_URL":
				checks.endpoint = env.Value == wantEndpoint
			}
		}
	}
}
