#!/usr/bin/env bash
set -euo pipefail
root=$(CDPATH='' cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
mkdir -p "$fixture/scripts" "$fixture/tools"
export DEMO_TEST_STATE="$fixture"

for port in 0 65536 01 -1 '1234\nheader injected yes'; do
    if bash "$root/scripts/https_proxy_config.sh" :8443 cert key backend "$port" \
        >"$fixture/config" 2>"$fixture/error"; then
        echo 'FAIL: invalid public port accepted' >&2; exit 1
    fi
    [[ ! -s "$fixture/config" ]]
done
if bash "$root/scripts/https_proxy_config.sh" :8443 cert key backend 12345 invalid \
    >"$fixture/config" 2>"$fixture/error"; then
    echo 'FAIL: invalid HSTS option accepted' >&2; exit 1
fi
[[ ! -s "$fixture/config" ]]

# Run the launcher through server startup without real containers or builds.
# A missing mock runtime socket stops it before pairing and population.
sed "s|/usr/local/libexec/durpdeploy-demo-firewall|$fixture/helper|g" \
    "$root/scripts/demo.sh" >"$fixture/scripts/demo.sh"
cp "$root/scripts/build_server.sh" "$root/scripts/build_metadata.sh" \
    "$root/scripts/https_proxy_config.sh" "$fixture/scripts/"
touch "$fixture/helper"
chmod 0700 "$fixture/helper"
cat >"$fixture/scripts/demo-firewall-watch.sh" <<'WATCH'
#!/usr/bin/env bash
touch "$DEMO_TEST_STATE/firewall-called" "$1/firewall.ready"
WATCH
cat >"$fixture/server" <<'SERVER'
#!/usr/bin/env bash
[[ ${1:-} == admin ]] && exit 0
printf 'http=%s\nagent=%s\nurl=%s\nmirror=%s\nsecret=%s\n' "$DURPDEPLOY_ADDR" \
    "$DURPDEPLOY_AGENT_LISTEN_ADDR" "$DURPDEPLOY_URL" \
    "${DURPDEPLOY_DOCKERHUB_MIRROR-unset}" "${DURPDEPLOY_SECRET_KEY-unset}" \
    >"$DEMO_TEST_STATE/settings"
printf '%s\n' '{"msg":"server starting","addr":"127.0.0.1:12345"}'
exec sleep 300
SERVER
cat >"$fixture/tools/go" <<'GO'
#!/usr/bin/env bash
while (($#)); do
    if [[ $1 == -o ]]; then cp "$DEMO_TEST_STATE/server" "$2"; exit; fi
    shift
done
exit 1
GO
cat >"$fixture/tools/podman" <<'PODMAN'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$DEMO_TEST_STATE/commands"
case "$1" in
    info)
        if [[ ${3:-} == '{{.Host.Security.Rootless}}' ]]; then
            printf '%s\n' "${DEMO_TEST_ROOTLESS:-true}"
        elif [[ ${3:-} == '{{.Host.RemoteSocket.Path}}' ]]; then
            printf '%s\n' "$DEMO_TEST_STATE/missing.sock"
        fi ;;
    context) printf '%s\n' "unix://$DEMO_TEST_STATE/missing.sock" ;;
    network) printf '%s\n' 172.17.0.1 ;;
    port) printf '%s\n' 127.0.0.1:34567 ;;
    run) cp "$DEMO_TEST_STATE"/tmp/demo.*/tls/Caddyfile "$DEMO_TEST_STATE/bootstrap.Caddyfile" ;;
    exec) cp "$DEMO_TEST_STATE"/tmp/demo.*/tls/Caddyfile "$DEMO_TEST_STATE/final.Caddyfile" ;;
esac
PODMAN
ln -s podman "$fixture/tools/docker"
for tool in make curl sqlite3; do
    printf '#!/usr/bin/env bash\nexit 0\n' >"$fixture/tools/$tool"
done
chmod 0700 "$fixture/server" "$fixture/tools/"*

launch() {
    if env -u DOCKER_HOST PATH="$fixture/tools:$PATH" DURPDEPLOY_CONTAINER_RUNTIME="$2" \
        DEMO_LOCAL_ONLY="$1" bash "$fixture/scripts/demo.sh" \
        >"$fixture/output" 2>&1; then
        echo 'FAIL: mock launcher unexpectedly completed' >&2; exit 1
    fi
}

assert_no_hsts() {
    if grep -Fq Strict-Transport-Security "$fixture/final.Caddyfile"; then
        echo 'FAIL: loopback demo enabled HSTS' >&2
        exit 1
    fi
}

# Invalid configuration must fail before runtime commands or state creation.
for invalid in invalid ''; do
    launch "$invalid" podman
    grep -q 'DEMO_LOCAL_ONLY must be 0 or 1' "$fixture/output"
    [[ ! -e "$fixture/commands" && ! -e "$fixture/tmp" ]]
done
for invalid in '' 'https://demo.test' 'demo.test:12345' 'demo.test/path' '127.0.0.1' 0x7f000001; do
    DEMO_HOSTNAME="$invalid" launch 0 docker
    grep -q 'DEMO_HOSTNAME must be a DNS hostname' "$fixture/output"
    [[ ! -e "$fixture/commands" && ! -e "$fixture/tmp" ]]
done
launch 1 docker
grep -q 'requires rootless Podman' "$fixture/output"
[[ ! -e "$fixture/commands" && ! -e "$fixture/tmp" ]]
DEMO_TEST_ROOTLESS=false launch 1 podman
grep -q 'requires rootless Podman' "$fixture/output"
[[ ! -e "$fixture/tmp" ]]
rm "$fixture/commands"

launch 1 podman
grep -q 'Start the selected local runtime socket' "$fixture/output"
grep -q -- '--publish 127.0.0.1::8443' "$fixture/commands"
if grep -q -- '--user ' "$fixture/commands"; then
    echo 'FAIL: rootless podman demo proxy unexpectedly set --user' >&2; exit 1
fi
grep -Fxq http=127.0.0.1:0 "$fixture/settings"
grep -Eq '^agent=127\.0\.0\.1:[0-9]+$' "$fixture/settings"
grep -Fxq url=https://127.0.0.1:34567 "$fixture/settings"
[[ ! -e "$fixture/firewall-called" ]]
grep -Fq 'header -Alt-Svc' "$fixture/bootstrap.Caddyfile"
grep -Fq 'h3=\":34567\"' "$fixture/final.Caddyfile"
assert_no_hsts
certificate=("$fixture"/tmp/demo.*/tls/cert.pem)
cert_check=$(openssl x509 -in "${certificate[0]}" -noout -checkip 127.0.0.1)
grep -q 'does match certificate' <<<"$cert_check"

# The default Docker launcher uses a localhost certificate and loopback HTTPS.
rm -rf "$fixture/tmp"
rm "$fixture/commands"
env -u DEMO_HOSTNAME -u DEMO_LOCAL_ONLY -u DOCKER_HOST \
    -u DURPDEPLOY_DOCKERHUB_MIRROR -u DURPDEPLOY_HTTPS_PROXY_IMAGE \
    PATH="$fixture/tools:$PATH" DURPDEPLOY_CONTAINER_RUNTIME=docker \
    bash "$fixture/scripts/demo.sh" >"$fixture/output" 2>&1 && exit 1
grep -q 'Start the selected local runtime socket' "$fixture/output"
grep -q -- '--publish 127.0.0.1::8443' "$fixture/commands"
grep -q -- "--user $(id -u):$(id -g)" "$fixture/commands"
grep -Fq 'docker.io/library/caddy:2-alpine@sha256:eb4d35b7452d1ab6171fbdbe8d9275b2301dad6dad92115d91e19fb9b24d510f' "$fixture/commands"
if grep -Fq 'harbor.durp.info' "$fixture/commands"; then
    echo 'FAIL: default demo launcher referenced private Harbor mirror' >&2; exit 1
fi
grep -Fxq http=172.17.0.1:0 "$fixture/settings"
grep -Eq '^agent=0\.0\.0\.0:[0-9]+$' "$fixture/settings"
grep -Fxq url=https://localhost:34567 "$fixture/settings"
grep -Fxq mirror=unset "$fixture/settings"
[[ ! -e "$fixture/firewall-called" ]]
assert_no_hsts
certificate=("$fixture"/tmp/demo.*/tls/cert.pem)
cert_check=$(openssl x509 -in "${certificate[0]}" -noout -checkhost localhost)
grep -q 'does match certificate' <<<"$cert_check"

# Mirror and proxy image overrides survive the DURPDEPLOY_* scrub, while secrets do not.
rm -rf "$fixture/tmp"
rm "$fixture/commands"
env -u DEMO_HOSTNAME -u DEMO_LOCAL_ONLY -u DOCKER_HOST \
    -u DURPDEPLOY_HTTPS_PROXY_IMAGE \
    DURPDEPLOY_SECRET_KEY=must-not-inherit \
    DURPDEPLOY_DOCKERHUB_MIRROR=harbor.durp.info/dockerhub/ \
    PATH="$fixture/tools:$PATH" DURPDEPLOY_CONTAINER_RUNTIME=docker \
    bash "$fixture/scripts/demo.sh" >"$fixture/output" 2>&1 && exit 1
grep -Fq 'harbor.durp.info/dockerhub/library/caddy:2-alpine@sha256:eb4d35b7452d1ab6171fbdbe8d9275b2301dad6dad92115d91e19fb9b24d510f' "$fixture/commands"
grep -Fxq mirror=harbor.durp.info/dockerhub "$fixture/settings"
if grep -Fxq secret=must-not-inherit "$fixture/settings"; then
    echo 'FAIL: demo inherited caller secret key' >&2; exit 1
fi

rm -rf "$fixture/tmp"
rm "$fixture/commands"
env -u DEMO_HOSTNAME -u DEMO_LOCAL_ONLY -u DOCKER_HOST \
    DURPDEPLOY_DOCKERHUB_MIRROR=harbor.durp.info/dockerhub \
    DURPDEPLOY_HTTPS_PROXY_IMAGE=localhost/custom-demo-caddy:test \
    PATH="$fixture/tools:$PATH" DURPDEPLOY_CONTAINER_RUNTIME=docker \
    bash "$fixture/scripts/demo.sh" >"$fixture/output" 2>&1 && exit 1
grep -Fq 'localhost/custom-demo-caddy:test' "$fixture/commands"

# The certificate SAN accepts long DNS names and digit-leading labels.
rm -rf "$fixture/tmp"
rm "$fixture/commands"
lan_hostname=$(printf '%063d.demo.3office' 1)
DEMO_HOSTNAME="$lan_hostname" launch 0 podman
grep -q 'Start the selected local runtime socket' "$fixture/output"
grep -q -- '--publish :8443' "$fixture/commands"
grep -Eq '^agent=0\.0\.0\.0:[0-9]+$' "$fixture/settings"
grep -Fxq "url=https://$lan_hostname:34567" "$fixture/settings"
[[ -e "$fixture/firewall-called" ]]
grep -Fq 'header -Alt-Svc' "$fixture/bootstrap.Caddyfile"
grep -Fq 'h3=\":34567\"' "$fixture/final.Caddyfile"
grep -Fq 'Strict-Transport-Security "max-age=86400"' "$fixture/final.Caddyfile"
certificate=("$fixture"/tmp/demo.*/tls/cert.pem)
cert_check=$(openssl x509 -in "${certificate[0]}" -noout -checkhost "$lan_hostname")
grep -q 'does match certificate' <<<"$cert_check"
printf 'Demo loopback launcher checks: PASS\n'
