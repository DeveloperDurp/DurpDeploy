#!/usr/bin/env bash
set -euo pipefail

root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
deployment="$root/charts/durpdeploy/templates/deployment.yaml"
service="$root/charts/durpdeploy/templates/service.yaml"
pvc="$root/charts/durpdeploy/templates/agent-identity-pvc.yaml"
values="$root/charts/durpdeploy/values.yaml"

for required in \
	'name: agent' \
	'containerPort: {{ .Values.agent.port }}' \
	'name: DURPDEPLOY_AGENT_LISTEN_ADDR' \
	'name: DURPDEPLOY_AGENT_PUBLIC_URL' \
	'name: DURPDEPLOY_AGENT_IDENTITY_DIR' \
	'name: DURPDEPLOY_EMBEDDED_AGENT_ENABLED' \
	'name: agent-identity' \
	'claimName: {{ include "durpdeploy.agentIdentityClaimName" . }}'; do
	grep -Fq "$required" "$deployment" || {
		printf 'agent Helm contract: deployment missing %s\n' "$required" >&2
		exit 1
	}
done
grep -Fq 'targetPort: agent' "$service"
grep -Fq 'kind: PersistentVolumeClaim' "$pvc"
grep -Fq 'existingClaim:' "$values"
grep -Fq 'size: 1Gi' "$values"
grep -Fq 'port: 23187' "$values"
grep -Fq 'listenAddress: ""' "$values"

if command -v helm >/dev/null 2>&1; then
	helm lint "$root/charts/durpdeploy" >/dev/null
	rendered=$(helm template contract "$root/charts/durpdeploy")
	grep -Fq 'name: agent-identity' <<<"$rendered"
	listen_addr=$(grep -A1 -F 'name: DURPDEPLOY_AGENT_LISTEN_ADDR' <<<"$rendered")
	grep -Fq 'value: "0.0.0.0:23187"' <<<"$listen_addr"
	embedded_agent=$(grep -A1 -F 'name: DURPDEPLOY_EMBEDDED_AGENT_ENABLED' <<<"$rendered")
	grep -Fq 'value: "false"' <<<"$embedded_agent"
	(cd "$root" && bash scripts/go_test.sh -race -count=1 ./charts/durpdeploy)
fi

printf '%s\n' 'agent Helm contract: PASS'
