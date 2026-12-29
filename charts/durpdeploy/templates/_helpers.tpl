{{/*
Expand the name of the chart.
*/}}
{{- define "durpdeploy.name" -}}
{{- default .Chart.Name .Values.nameOverride | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/* Persistent claim containing the server identity used for agent mTLS. */}}
{{- define "durpdeploy.agentIdentityClaimName" -}}
{{- default (printf "%s-agent-identity" (include "durpdeploy.fullname" .)) .Values.agent.persistence.existingClaim -}}
{{- end }}

{{/*
Create a default fully qualified app name.
*/}}
{{- define "durpdeploy.fullname" -}}
{{- if .Values.fullnameOverride }}
{{- .Values.fullnameOverride | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- $name := default .Chart.Name .Values.nameOverride }}
{{- if contains $name .Release.Name }}
{{- .Release.Name | trunc 63 | trimSuffix "-" }}
{{- else }}
{{- printf "%s-%s" .Release.Name $name | trunc 63 | trimSuffix "-" }}
{{- end }}
{{- end }}
{{- end }}

{{/*
Chart name and version label value.
*/}}
{{- define "durpdeploy.chart" -}}
{{- printf "%s-%s" .Chart.Name .Chart.Version | replace "+" "_" | trunc 63 | trimSuffix "-" }}
{{- end }}

{{/*
Common labels — every resource gets these.
*/}}
{{- define "durpdeploy.labels" -}}
helm.sh/chart: {{ include "durpdeploy.chart" . }}
{{ include "durpdeploy.selectorLabels" . }}
{{- if .Chart.AppVersion }}
app.kubernetes.io/version: {{ .Chart.AppVersion | quote }}
{{- end }}
app.kubernetes.io/managed-by: {{ .Release.Service }}
{{- end }}

{{/*
Selector labels — must be stable across upgrades.
*/}}
{{- define "durpdeploy.selectorLabels" -}}
app.kubernetes.io/name: {{ include "durpdeploy.name" . }}
app.kubernetes.io/instance: {{ .Release.Name }}
{{- end }}

{{/*
ServiceAccount name.
*/}}
{{- define "durpdeploy.serviceAccountName" -}}
{{- if .Values.serviceAccount.create }}
{{- default (include "durpdeploy.fullname" .) .Values.serviceAccount.name }}
{{- else }}
{{- default "default" .Values.serviceAccount.name }}
{{- end }}
{{- end }}

{{/*
Image reference, with chart-level default for tag.
*/}}
{{- define "durpdeploy.image" -}}
{{- $tag := .Values.image.tag | default .Chart.AppVersion -}}
{{- printf "%s:%s" .Values.image.repository $tag -}}
{{- end }}

{{/*
Postgres Secret name — operator-managed by default, the chart only
renders one when postgres.enabled is true AND no existingSecret is set.
*/}}
{{- define "durpdeploy.postgresSecretName" -}}
{{- if .Values.postgres.existingSecret -}}
{{- .Values.postgres.existingSecret -}}
{{- else -}}
{{- include "durpdeploy.fullname" . -}}-postgres
{{- end -}}
{{- end }}

{{/*
Secret key Secret name.
*/}}
{{- define "durpdeploy.secretKeyName" -}}
{{- if .Values.secretKey.existingSecret -}}
{{- .Values.secretKey.existingSecret -}}
{{- else -}}
{{- include "durpdeploy.fullname" . -}}-secret-key
{{- end -}}
{{- end }}

{{/*
Validate a listener port and derive or validate its listenAddress override.
*/}}
{{- define "durpdeploy.listenAddress" -}}
{{- $portStr := "" -}}
{{- if not (kindIs "invalid" .port) -}}
{{- $portStr = trim (toString .port) -}}
{{- end -}}
{{- if not (regexMatch "^[1-9][0-9]*$" $portStr) -}}
{{- fail (printf "%s.port must be between 1 and 65535, got %v" .name .port) -}}
{{- end -}}
{{- $port := atoi $portStr -}}
{{- if gt $port 65535 -}}
{{- fail (printf "%s.port must be between 1 and 65535, got %v" .name .port) -}}
{{- end -}}
{{- $listen := "" -}}
{{- if not (kindIs "invalid" .listenAddress) -}}
{{- $listen = trim (toString .listenAddress) -}}
{{- end -}}
{{- if eq $listen "" -}}
{{- printf "0.0.0.0:%d" $port -}}
{{- else -}}
{{- $listenPortMatch := regexFind ":[0-9]+$" $listen -}}
{{- if not $listenPortMatch -}}
{{- fail (printf "%s.listenAddress (%q) must include a numeric port matching %s.port (%d)" .name $listen .name $port) -}}
{{- end -}}
{{- $listenPortStr := trimPrefix ":" $listenPortMatch -}}
{{- if not (regexMatch "^[1-9][0-9]*$" $listenPortStr) -}}
{{- fail (printf "%s.listenAddress (%q) must use a canonical base-10 port without leading zeros matching %s.port (%d)" .name $listen .name $port) -}}
{{- end -}}
{{- $listenPort := atoi $listenPortStr -}}
{{- if ne $listenPort $port -}}
{{- fail (printf "%s.listenAddress port (%d) must match %s.port (%d)" .name $listenPort .name $port) -}}
{{- end -}}
{{- $listen -}}
{{- end -}}
{{- end }}

{{/*
Effective DURPDEPLOY_AGENT_LISTEN_ADDR derived from agent.port or validated
against an explicit agent.listenAddress override.
*/}}
{{- define "durpdeploy.agentListenAddress" -}}
{{- range .Values.extraEnv -}}
{{- if eq (include "durpdeploy.mapGet" (dict "map" . "key" "name")) "DURPDEPLOY_AGENT_LISTEN_ADDR" -}}
{{- fail "extraEnv must not set DURPDEPLOY_AGENT_LISTEN_ADDR; configure agent.port and agent.listenAddress instead" -}}
{{- end -}}
{{- end -}}
{{- include "durpdeploy.listenAddress" (dict "name" "agent" "port" .Values.agent.port "listenAddress" .Values.agent.listenAddress) -}}
{{- end }}

{{/*
Effective DURPDEPLOY_METRICS_LISTEN_ADDR with port-isolation and override
consistency validation when metrics are enabled.
*/}}
{{- define "durpdeploy.metricsListenAddress" -}}
{{- $listen := include "durpdeploy.listenAddress" (dict "name" "metrics" "port" .Values.metrics.port "listenAddress" .Values.metrics.listenAddress) -}}
{{- $port := atoi (trim (toString .Values.metrics.port)) -}}
{{- $httpPort := int .Values.service.targetPort -}}
{{- $agentListen := include "durpdeploy.agentListenAddress" . -}}
{{- $agentPort := atoi (trim (toString .Values.agent.port)) -}}
{{- if or (eq $port $httpPort) (eq $port $agentPort) -}}
{{- fail (printf "metrics.port (%d) must not overlap service.targetPort (%d), agent.port (%d), or agent.listenAddress (%s)" $port $httpPort $agentPort $agentListen) -}}
{{- end -}}
{{- $listen -}}
{{- end }}

{{/*
Return a non-nil string entry from a map, or "" when the map or key is missing
or null. Avoids Sprig dig failures on Kubernetes JSON null maps.
*/}}
{{- define "durpdeploy.mapGet" -}}
{{- if and .map (kindIs "map" .map) (hasKey .map .key) -}}
{{- $val := index .map .key -}}
{{- if not (kindIs "invalid" $val) -}}
{{- toString $val -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Return "true" when a Secret looked up during an upgrade is owned by this
Helm release, or "" otherwise.
*/}}
{{- define "durpdeploy.isHelmOwnedSecret" -}}
{{- $root := .root -}}
{{- $existing := .existing -}}
{{- if not (hasKey . "existing") -}}
{{- $existing = lookup "v1" "Secret" $root.Release.Namespace .secretName -}}
{{- end -}}
{{- if and $root.Release.IsUpgrade $existing (kindIs "map" $existing) (hasKey $existing "metadata") -}}
{{- $meta := index $existing "metadata" -}}
{{- if and $meta (kindIs "map" $meta) -}}
{{- $managedBy := include "durpdeploy.mapGet" (dict "map" (index $meta "labels") "key" "app.kubernetes.io/managed-by") -}}
{{- $ann := index $meta "annotations" -}}
{{- $relName := include "durpdeploy.mapGet" (dict "map" $ann "key" "meta.helm.sh/release-name") -}}
{{- $relNS := include "durpdeploy.mapGet" (dict "map" $ann "key" "meta.helm.sh/release-namespace") -}}
{{- if and (eq $managedBy "Helm") (eq $relName $root.Release.Name) (eq $relNS $root.Release.Namespace) -}}
{{- "true" -}}
{{- end -}}
{{- end -}}
{{- end -}}
{{- end }}

{{/*
Resolve base64 data for an opt-in chart-managed Secret without ever rendering
an empty key or overwriting a live Secret on upgrade. Returns "" when the chart
should not render the Secret.
*/}}
{{- define "durpdeploy.resolveManagedSecretData" -}}
{{- $root := .root -}}
{{- $existingSecret := trim (ternary "" (toString .existingSecret) (kindIs "invalid" .existingSecret)) -}}
{{- $existing := lookup "v1" "Secret" $root.Release.Namespace .secretName -}}
{{- $helmOwned := eq (include "durpdeploy.isHelmOwnedSecret" (dict "root" $root "secretName" .secretName "existing" $existing)) "true" -}}
{{- if ne $existingSecret "" -}}
{{- if $helmOwned -}}
{{- $policy := "" -}}
{{- if and $existing (kindIs "map" $existing) (hasKey $existing "metadata") -}}
{{- $meta := index $existing "metadata" -}}
{{- if and $meta (kindIs "map" $meta) -}}
{{- $policy = include "durpdeploy.mapGet" (dict "map" (index $meta "annotations") "key" "helm.sh/resource-policy") -}}
{{- end -}}
{{- end -}}
{{- if ne $policy "keep" -}}
{{- fail (printf "%s=%q targets Secret %q still owned by this Helm release without helm.sh/resource-policy=keep; Helm would delete it during upgrade. Copy the Secret to a distinct name for %s, or run one upgrade without setting %s first so Helm records helm.sh/resource-policy=keep" .existingPath $existingSecret .secretName .existingPath .existingPath) -}}
{{- end -}}
{{- end -}}
{{- else -}}
{{- $rawValue := ternary "" (toString .value) (kindIs "invalid" .value) -}}
{{- $checkValue := ternary (trim $rawValue) $rawValue .trimValue -}}
{{- $replaceStr := "" -}}
{{- if not (kindIs "invalid" .replaceOnRevision) -}}
{{- $replaceStr = trim (toString .replaceOnRevision) -}}
{{- end -}}
{{- $replaceRev := 0 -}}
{{- if and (ne $replaceStr "") (ne $replaceStr "0") -}}
{{- if regexMatch "^[1-9][0-9]*$" $replaceStr -}}
{{- $replaceRev = atoi $replaceStr -}}
{{- else -}}
{{- fail (printf "%s must be a positive release revision integer (or 0/unset), got %v" .replacePath .replaceOnRevision) -}}
{{- end -}}
{{- end -}}
{{- $existingData := "" -}}
{{- if and $existing (kindIs "map" $existing) (hasKey $existing "data") -}}
{{- $existingData = include "durpdeploy.mapGet" (dict "map" (index $existing "data") "key" .dataKey) -}}
{{- end -}}
{{- $existingPlain := "" -}}
{{- if ne $existingData "" -}}
{{- $decoded := $existingData | b64dec -}}
{{- $existingPlain = ternary (trim $decoded) $decoded .trimValue -}}
{{- end -}}
{{- if not (or .create $helmOwned) -}}
{{- if ne $checkValue "" -}}
{{- fail (printf "%s is set, but %s is false; set %s=true to manage Secret %q with Helm, or unset %s to manage it outside Helm" .valuePath .createPath .createPath .secretName .valuePath) -}}
{{- end -}}
{{- else if and (ne $checkValue "") (ne $existingPlain "") (ne $checkValue $existingPlain) -}}
{{- if eq $replaceRev (int $root.Release.Revision) -}}
{{- $checkValue | b64enc -}}
{{- else -}}
{{- fail (printf "%s differs from live Secret %q key %q; refusing to overwrite on revision %d. Unset %s (or set %s=\"\") to preserve the live Secret, switch to %s, or pass --set %s=%d to intentionally replace it on this revision" .valuePath .secretName .dataKey $root.Release.Revision .valuePath .valuePath .existingPath .replacePath $root.Release.Revision) -}}
{{- end -}}
{{- else if ne $existingPlain "" -}}
{{- $existingData -}}
{{- else if ne $checkValue "" -}}
{{- $checkValue | b64enc -}}
{{- else if and $helmOwned (not .create) -}}
{{- fail (printf "Secret %q is managed by this Helm release and does not hold a non-empty %q key; populate it, pass --set %s=true --set %s=..., or switch to %s" .secretName .dataKey .createPath .valuePath .existingPath) -}}
{{- else -}}
{{- fail (printf "%s must be non-empty when %s=true and Secret %q does not already hold a non-empty %q key; pass --set %s=..., use %s, or set %s=false and manage the Secret outside Helm" .valuePath .createPath .secretName .dataKey .valuePath .existingPath .createPath) -}}
{{- end -}}
{{- end -}}
{{- end }}
