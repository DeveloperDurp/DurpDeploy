"""Run approved package deployments in two stock ArgoCD installations."""

import base64
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack, closing
import html
import http.client
import http.cookiejar
import http.server
import io
import json
import os
from pathlib import Path
import re
import secrets
import socket
import sqlite3
import ssl
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
import zipfile


APP_PROJECT = "dd-stock"
ACCOUNT = "dd-stock"
CLUSTER_SERVER = "https://kubernetes.default.svc"
NAMESPACES = {"dev": "dd-stock-dev", "tst": "dd-stock-tst"}
EXTERNAL_PROJECT = "dd-stock-external"
EXTERNAL_NAMESPACE = "dd-stock-external"
VERSIONS = ("1.0.0", "1.0.1")


def run(*args):
    return subprocess.check_output(args, text=True, timeout=90)


def eventually(check, message, timeout=90, interval=0.5):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        time.sleep(interval)
    raise AssertionError(message)


class HTTP:
    def __init__(self, origin, context, cookies=False):
        self.origin = origin
        handlers = [
            urllib.request.HTTPSHandler(context=context), urllib.request.ProxyHandler({})
        ]
        if cookies:
            handlers.append(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
        self.opener = urllib.request.build_opener(*handlers)

    def send(self, method, path, payload=None, token="", *, form=False, referer=""):
        headers = {}
        if token:
            headers["Authorization"] = "Bearer " + token
        body = None
        if payload is not None:
            if form:
                headers.update({
                    "Content-Type": "application/x-www-form-urlencoded",
                    "Origin": self.origin,
                    "Referer": self.origin + referer,
                })
                body = urllib.parse.urlencode(payload).encode()
            else:
                headers["Content-Type"] = "application/json"
                body = json.dumps(payload).encode()
        request = urllib.request.Request(self.origin + path, body, headers, method=method)
        try:
            with self.opener.open(request, timeout=30) as response:
                return response.status, response.read()
        except urllib.error.HTTPError as error:
            with error:
                return error.code, error.read()

    def json(self, method, path, payload=None, token="", expected=200):
        status, body = self.send(method, path, payload, token)
        data = json.loads(body) if body.startswith((b"{", b"[")) else {}
        if status != expected:
            message = data.get("message", data.get("error", "")) if isinstance(data, dict) else ""
            # Withhold response data on credential endpoints.
            if path.endswith(("/session", "/token")):
                message = ""
            raise AssertionError(f"{method} {path} returned {status}, expected {expected}. {message}")
        return data


def patch_data(cluster, resource, name, changes):
    cluster.control(
        "patch", resource, name, "--type=merge", "-p",
        json.dumps({"data": changes}),
    )


def apply_object(cluster, document):
    result = subprocess.run(
        cluster.kube_args + ["apply", "-f", "-"], input=json.dumps(document),
        text=True, capture_output=True, timeout=30,
    )
    assert result.returncode == 0, (
        f"Could not apply test {document['kind']} {document['metadata']['name']}"
    )


class StockArgo:
    def __init__(self, work, kubectl, cluster, namespace, destinations):
        inspect = json.loads((work / f"{cluster}.inspect.json").read_text())[0]
        network = inspect["NetworkSettings"]["Networks"]["kind"]
        self.host = network["IPAddress"]
        self.gateway = network["Gateway"]
        self.namespace = namespace
        self.destinations = destinations
        self.forward_log = work / f"{namespace}-forward.log"
        self.kube_args = [
            kubectl, "--kubeconfig", str(work / f"{cluster}.conf"),
            "--server", f"https://{self.host}:6443", "--tls-server-name", "localhost",
            "--request-timeout=20s",
        ]
        assert self.kube("get", "node", cluster + "-control-plane", "-o", "name").strip()

    def kube(self, *args):
        return run(*self.kube_args, *args)

    def control(self, *args):
        return self.kube("-n", self.namespace, *args)

    def absent(self, target):
        for kind, name in (("appproject", APP_PROJECT), ("application", target)):
            assert not self.control("get", kind, name, "--ignore-not-found", "-o", "name")
        repos = self.control(
            "get", "secrets", "-l", "argocd.argoproj.io/secret-type=repository",
            "-o", "name",
        )
        assert not repos, "ArgoCD contains a repository after a read-only operation"
        assert not self.kube(
            "-n", self.destinations[target], "get", "cm", "sync-proof",
            "--ignore-not-found", "-o", "name",
        ), "The destination already contains a workload"

    def verify_workload(self, application, version):
        config = json.loads(self.kube(
            "-n", self.destinations[application], "get", "cm", "sync-proof", "-o", "json",
        ))
        assert config["data"]["version"] == version
        assert config["metadata"]["annotations"]["argocd.argoproj.io/installation-id"] == self.namespace

    def api_origin(self, cleanup):
        with self.forward_log.open("w") as log:
            process = subprocess.Popen(
                self.kube_args + [
                    "-n", self.namespace, "port-forward", f"svc/{self.namespace}-server", ":443",
                    f"--address={self.gateway}", "--pod-running-timeout=45s",
                ],
                stdout=log, stderr=log,
            )

        def stop():
            process.terminate()
            process.wait(timeout=10)

        cleanup.callback(stop)

        def listening():
            output = self.forward_log.read_text()
            if process.poll() is not None:
                raise AssertionError(f"ArgoCD test port-forward failed: {output}")
            match = re.search(rf"Forwarding from {re.escape(self.gateway)}:(\d+) ->", output)
            return f"https://{self.gateway}:{match[1]}" if match else None

        return eventually(listening, "ArgoCD test port-forward did not listen on the Kind bridge", 60)

    def prepare(self, cert, cleanup):
        workload_namespaces = self.destinations.values()
        apply_object(self, {
            "apiVersion": "v1", "kind": "Secret",
            "metadata": {
                "name": "stock-scoped-cluster", "namespace": self.namespace,
                "labels": {"argocd.argoproj.io/secret-type": "cluster"},
            },
            "type": "Opaque",
            "stringData": {
                "name": "in-cluster", "server": CLUSTER_SERVER,
                "namespaces": ",".join(workload_namespaces), "clusterResources": "false",
                "config": "{}",
            },
        })
        for namespace in workload_namespaces:
            self.kube("create", "namespace", namespace)
        self.http = HTTP(self.api_origin(cleanup), ssl.create_default_context(cafile=str(cert)))

        def server_version():
            try:
                return self.http.json("GET", "/api/version")["Version"]
            except urllib.error.URLError:
                return None

        version = eventually(server_version, "ArgoCD's test API did not start with the scoped TLS certificate")
        assert version.startswith("v3.6.1"), version
        raw = self.control("get", "secret", "argocd-initial-admin-secret", "-o", "json")
        password = base64.b64decode(json.loads(raw)["data"]["password"]).decode()
        admin = self.http.json("POST", "/api/v1/session", {"username": "admin", "password": password})
        self.token = self.http.json(
            "POST", f"/api/v1/account/{ACCOUNT}/token",
            {"id": "stock-test", "expiresIn": 3600}, admin["token"],
        )["token"]
        user = self.http.json("GET", "/api/v1/session/userinfo", token=self.token)
        assert user["loggedIn"] and user["username"] in (ACCOUNT, f"{ACCOUNT}:apiKey"), user
        settings = self.http.json("GET", "/api/v1/settings", token=self.token)
        assert settings["controllerNamespace"] == self.namespace
        assert settings["installationID"] == self.namespace
        def has_trust():
            result = subprocess.run(
                self.kube_args + [
                    "-n", self.namespace, "exec", f"deploy/{self.namespace}-repo-server",
                    "--", "cat", f"/app/config/tls/{self.gateway}",
                ],
                text=True, capture_output=True, timeout=30,
            )
            return cert.read_text() in result.stdout

        eventually(has_trust, "ArgoCD repo-server did not mount test TLS trust")
        print(f"Running stock ArgoCD {version} with non-admin account {ACCOUNT}")

    def policy(
        self, origin, sources=(), deny_sync=False, *, project=APP_PROJECT,
        applications=None, project_actions=("get", "create", "update"),
    ):
        if applications is None:
            applications = tuple(self.destinations)
        subject = "role:dd-stock"
        rules = [f"g, {ACCOUNT}, {subject}"]

        def allow(resource, action, obj):
            rules.append(f"p, {subject}, {resource}, {action}, {obj}, allow")

        for action in project_actions:
            allow("projects", action, project)
        for name in applications:
            for action in ("get", "create", "update", "sync"):
                if not (deny_sync and action == "sync" and name == NAMESPACES["dev"]):
                    allow("applications", action, f"{project}/{name}")
        allow("clusters", "get", CLUSTER_SERVER)
        for source in sources or (origin + "/argocd/sources/*",):
            allow("repositories", "get", f"{project}/{source}")
            allow("repositories", "create", f"{project}/{source}")
            if "update" in project_actions:
                allow("repositories", "update", source)
        patch_data(self, "cm", "argocd-rbac-cm", {
            "policy.default": "role:dd-stock-empty", "policy.csv": "\n".join(rules),
        })
        app = f"{project}/{applications[0]}"
        eventually(
            lambda: self.can("applications", "get", app) == "yes"
            and self.can("applications", "sync", app) == ("no" if deny_sync else "yes")
            and self.can("projects", "get", project) == ("yes" if "get" in project_actions else "no"),
            "ArgoCD did not load the scoped account's RBAC",
        )

    def can(self, resource, verb, obj):
        escaped = urllib.parse.quote(obj, safe="")
        return self.http.json(
            "GET", f"/api/v1/account/can-i/{resource}/{verb}/{escaped}", token=self.token,
        )["value"]

    def confirm_repository_absence(self, source, project=APP_PROJECT):
        obj = f"{project}/{source}"
        eventually(
            lambda: self.can("repositories", "get", obj) == "yes",
            "Stock can-i did not recognize the exact qualified repository",
        )
        assert self.can("repositories", "get", "unused/" + source) == "no"
        escaped = urllib.parse.quote(source, safe="")
        status, _ = self.http.send(
            "GET", f"/api/v1/repositories/{escaped}?appProject={project}", token=self.token,
        )
        assert status == 403, f"Expected stock absent-repository GET to return 403, got {status}"
        print("Scoped can-i repositories,get returned yes for the exact URL. Missing repository GET returned 403.")


def local_port():
    with socket.socket() as listener:
        listener.bind(("127.0.0.1", 0))
        return listener.getsockname()[1]


def packages():
    result = {}
    for version in VERSIONS:
        content = io.BytesIO()
        with zipfile.ZipFile(content, "w") as bundle:
            bundle.writestr(
                "manifests/configmap.yaml",
                "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: sync-proof\n"
                f'data:\n  version: "{version}"\n',
            )
        result[f"/test-package/{version}.zip"] = content.getvalue()
    return result


def tls_proxy(gateway, backend, cert, key):
    zip_paths = packages()

    class Proxy(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            self.forward()

        def do_POST(self):
            self.forward()

        def do_PUT(self):
            self.forward()

        def forward(self):
            if self.path in zip_paths:
                body = zip_paths[self.path]
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
                return
            connection = http.client.HTTPConnection("127.0.0.1", backend, timeout=50)
            try:
                body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
                headers = dict(self.headers.items())
                headers["X-Forwarded-Proto"] = "https"
                connection.request(self.command, self.path, body, headers)
                response = connection.getresponse()
                data = response.read()
                self.send_response(response.status)
                for name, value in response.getheaders():
                    if name.lower() not in ("connection", "transfer-encoding", "content-length"):
                        self.send_header(name, value)
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            finally:
                connection.close()

        def log_message(self, *_):
            pass

    proxy = http.server.ThreadingHTTPServer((gateway, 0), Proxy)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(cert, key)
    proxy.socket = context.wrap_socket(proxy.socket, server_side=True)
    threading.Thread(target=proxy.serve_forever, daemon=True).start()
    return proxy


def no_sync_permission(body):
    text = html.unescape(body.decode()).lower()
    return all(word in text for word in ("applications", "sync", APP_PROJECT, NAMESPACES["dev"]))


def validate_web_denial(origin, tls, email, password, project, release, environment):
    web = HTTP(origin, tls, cookies=True)
    web.send("GET", "/login")
    status, _ = web.send(
        "POST", "/login", {"email": email, "password": password}, form=True, referer="/login",
    )
    assert status == 200, f"DurpDeploy browser login returned {status}"
    path = f"/projects/{project}/deploy"
    status, body = web.send("GET", path + f"?operation=argocd&release_id={release}")
    assert status == 200
    match = re.search(rb'name="csrf-token" content="([^"]+)"', body)
    assert match, "The signed-in deploy form did not render its CSRF token"
    status, body = web.send("POST", path, {
        "csrf_token": match[1].decode(), "operation": "argocd",
        "release_id": release, "environment_id": environment,
    }, form=True, referer=path)
    assert status in (403, 422), f"DurpDeploy web preflight returned {status}"
    assert no_sync_permission(body), "The deploy form did not show the missing action and object"
    print("Signed-in web deploy reported missing applications,sync before approval.")


def verify(binary, work, backend, proxy, cert, argos):
    origin = f"https://{argos[0].gateway}:{proxy.server_port}"
    tls = ssl.create_default_context(cafile=str(cert))
    client = HTTP(origin, tls)
    email = "argocd-stock@example.test"
    password = secrets.token_urlsafe(32)
    database = work / "e2e.db"
    env = {key: os.environ[key] for key in ("PATH", "HOME") if key in os.environ}
    env.update(
        DURPDEPLOY_DB=str(database),
        DURPDEPLOY_URL=origin,
        DURPDEPLOY_ADDR=f"127.0.0.1:{backend}",
        DURPDEPLOY_SECRET_KEY=base64.b64encode(secrets.token_bytes(32)).decode(),
        DURPDEPLOY_AGENT_LISTEN_ADDR="127.0.0.1:0",
        DURPDEPLOY_EMBEDDED_AGENT_ENABLED="false",
        DURPDEPLOY_CONTAINER_RUNTIME=os.environ["KIND_EXPERIMENTAL_PROVIDER"],
        SSL_CERT_FILE=str(cert),
    )
    # CLI output and server logs can contain credentials. Keep them in the private test directory.
    try:
        created = subprocess.run(
            [binary, "admin", "create", "--email", email, "--password", password],
            env=env, cwd=work, capture_output=True, timeout=45,
        )
    except subprocess.TimeoutExpired:
        raise AssertionError("Timed out creating the temporary DurpDeploy admin") from None
    assert created.returncode == 0, "Could not create the temporary DurpDeploy admin"
    token = subprocess.check_output(
        [binary, "tokens", "create", "--user", email, "--name", "argocd-stock"],
        env=env, cwd=work, text=True, timeout=45, stderr=subprocess.PIPE,
    ).strip()

    def api(method, path, payload=None, expected=200):
        return client.json(method, "/api/v1" + path, payload, token, expected)

    with (work / "durpdeploy.log").open("wb") as log:
        server = subprocess.Popen([binary], cwd=work, env=env, stdout=log, stderr=log)
    try:
        def healthy():
            connection = http.client.HTTPConnection("127.0.0.1", backend, timeout=3)
            try:
                connection.request("GET", "/healthz")
                return connection.getresponse().status == 200
            except (OSError, http.client.HTTPException):
                return False
            finally:
                connection.close()

        eventually(healthy, "DurpDeploy did not start", 45)
        with closing(sqlite3.connect(
            f"{database.as_uri()}?mode=rw", uri=True, isolation_level=None,
        )) as fixture_db:
            verify_deployments(api, client, token, cert, argos, origin, tls, email, password, fixture_db)
    finally:
        server.terminate()
        server.wait(timeout=30)


def save_package_target(api, base, environment, instance, argo, app_project, application, revision=None):
    instance_id, credential = instance
    body = {
        "environment_id": environment, "manifest_path": "manifests",
        "new_target": {
            "instance_id": instance_id, "credential_id": credential,
            "application": {
                "project": app_project, "name": application, "namespace": argo.namespace,
                "destination": {"name": "in-cluster", "namespace": argo.destinations[application]},
            },
        },
    }
    if revision is not None:
        body["revision"] = revision
    return api("PUT", base + "/argocd/application", body)


def submit(api, base, plan):
    inputs = {key: plan[key] for key in ("release_id", "environment_id", "connection_revision", "fingerprint")}
    deployment = api("POST", base + "/argocd/sync", inputs | {"plan_id": plan["id"]}, 201)
    assert deployment["status"] == "pending_approval"
    return f"/deployments/{deployment['id']}"


def approve_and_wait(api, path, want, *, fixture_db=None):
    api("POST", path + "/approve", {})
    terminal = ("succeeded", "failed", "cancelled", "rejected", "cleanup_unconfirmed")
    deployment_id = int(path.rsplit("/", 1)[1])

    def settled():
        status = api("GET", path)["status"]
        if fixture_db is not None and status == "running":
            # Accelerate observation after confirmed submission in the test database.
            # Preserve the default intervals for setup and policy cache convergence.
            fixture_db.execute(
                "UPDATE argocd_sync_requests SET last_checked_at = 0 "
                "WHERE deployment_id = ? AND state != 'finished' AND last_checked_at BETWEEN 1 AND ? "
                "AND EXISTS (SELECT 1 FROM argocd_package_operations AS op "
                "WHERE op.deployment_id = argocd_sync_requests.deployment_id AND op.phase = 'observing')",
                (deployment_id, int(time.time()) - 2),
            )
        return status if status in terminal else None

    status = eventually(settled, f"{path} did not reach a terminal status", 180)
    if status != want:
        for entry in api("GET", path + "/logs"):
            print(entry["line"])
        raise AssertionError(f"{path} ended as {status}, expected {want}")


def verify_deployments(api, client, token, cert, argos, origin, tls, email, password, fixture_db):
    instances = []
    for index, argo in enumerate(argos):
        argo.policy(origin)
        instance = api("POST", "/admin/argocd/instances", {
            "name": f"Stock ArgoCD {index + 1}", "url": argo.http.origin,
            "token": argo.token, "ca": cert.read_text(),
        }, 201)
        path = f"/admin/argocd/instances/{instance['id']}"
        credential = api("GET", path)["credentials"][0]["id"]
        instances.append((instance["id"], credential))
    environments = {
        stage: api("POST", "/environments", {"name": stage}, 201)["id"]
        for stage in NAMESPACES
    }
    lifecycle = api("POST", "/lifecycles", {"name": "Stock verification"}, 201)["id"]
    for environment in environments.values():
        api("POST", f"/lifecycles/{lifecycle}/stages", {
            "environment_id": environment, "requires_approval": True,
        }, 201)
    project = api("POST", "/projects", {"name": "Scoped ArgoCD verification", "lifecycle_id": lifecycle}, 201)
    base = f"/projects/{project['id']}"
    api("PUT", base + "/package-repository", {
        "url_template": origin + "/test-package/{version}.zip", "auth_type": "noauth",
    })

    def target(stage, index, revision=None):
        return save_package_target(
            api, base, environments[stage], instances[index], argos[index], APP_PROJECT, NAMESPACES[stage], revision,
        )

    def plan_data(release, stage):
        return {"release_id": release, "environment_id": environments[stage]}

    def deploy(release, version, stage, index, change="", *, normal_polling=False):
        plan = api("POST", base + "/argocd/application-plan", plan_data(release, stage))
        assert not plan["create_namespace"], "The test cluster only authorizes existing namespaces"
        assert plan.get("app_project_to_create", "") == (APP_PROJECT if change == "create" else ""), plan
        assert plan.get("app_project_to_update", "") == (APP_PROJECT if change == "update" else ""), plan
        deployment = submit(api, base, plan)
        if change == "create":
            argos[index].absent(NAMESPACES[stage])
        approve_and_wait(api, deployment, "succeeded", fixture_db=None if normal_polling else fixture_db)
        argos[index].verify_workload(NAMESPACES[stage], version)
        print(f"{deployment} deployed release {version} to {stage} on stock instance {index + 1}.")

    first = api("POST", base + "/releases", {"version": VERSIONS[0]}, 201)["id"]
    second = api("POST", base + "/releases", {"version": VERSIONS[1]}, 201)["id"]
    argo = argos[0]
    argo.absent(NAMESPACES["dev"])
    dev = target("dev", 0)
    tst = target("tst", 0)
    first_sources = (dev["source_url"], tst["source_url"])
    assert len(set(first_sources)) == 2
    argo.policy(origin, first_sources, deny_sync=True)
    argo.confirm_repository_absence(dev["source_url"])
    path = "/api/v1" + base + "/argocd/application-plan"
    status, error = client.send("POST", path, plan_data(first, "dev"), token)
    assert status == 422, f"DurpDeploy API preflight returned {status}"
    assert no_sync_permission(error), "The API error did not show the missing action and object"
    assert json.loads(error)["permission"] == {
        "resource": "applications", "action": "sync",
        "object": f"{APP_PROJECT}/{NAMESPACES['dev']}",
    }, "The API did not return structured permission details"
    print("Public API reported missing applications,sync before approval.")
    validate_web_denial(origin, tls, email, password, project["id"], first, environments["dev"])
    argo.absent(NAMESPACES["dev"])

    argo.policy(origin, first_sources)
    plan = api("POST", base + "/argocd/application-plan", plan_data(first, "dev"))
    pending = submit(api, base, plan)
    argo.policy(origin, first_sources, deny_sync=True)
    approve_and_wait(api, pending, "failed")
    argo.absent(NAMESPACES["dev"])
    messages = "\n".join(entry["line"] for entry in api("GET", pending + "/logs"))
    assert no_sync_permission(messages.encode()), "The deployment did not fail on the removed permission"
    print("Pre-sync auth denial failed terminally before any writes. Retrying through the same queue.")
    argo.policy(origin, first_sources)
    deploy(first, VERSIONS[0], "dev", 0, "create", normal_polling=True)
    deploy(second, VERSIONS[1], "dev", 0)
    deploy(second, VERSIONS[1], "tst", 0, "update")
    shared = json.loads(argo.control("get", "appproject", APP_PROJECT, "-o", "json"))
    for field in ("clusterResourceWhitelist", "namespaceResourceWhitelist"):
        assert shared["spec"][field] == [{"group": "*", "kind": "*"}]
    assert not shared["spec"].get("clusterResourceBlacklist")
    assert set(shared["spec"]["sourceRepos"]) == set(first_sources)
    actual = {(item["server"], item["namespace"]) for item in shared["spec"]["destinations"]}
    assert actual == {(CLUSTER_SERVER, namespace) for namespace in NAMESPACES.values()}
    print("The managed AppProject admits both exact sources and existing namespaces without clusters,update.")

    argo = argos[1]
    argo.absent(NAMESPACES["dev"])
    moved = target("dev", 1, dev["connection"]["revision"])
    argo.policy(origin, (moved["source_url"],))
    argo.confirm_repository_absence(moved["source_url"])
    deploy(second, VERSIONS[1], "dev", 1, "create")
    argos[0].verify_workload(NAMESPACES["dev"], VERSIONS[1])
    print("Moving dev deployed the selected release to the other clean ArgoCD instance.")
    verify_external_project(api, argo, instances[1], origin, lifecycle, environments["dev"], fixture_db)


def verify_external_project(api, argo, instance, origin, lifecycle, environment, fixture_db):
    apply_object(argo, {
        "apiVersion": "argoproj.io/v1alpha1", "kind": "AppProject",
        "metadata": {"name": EXTERNAL_PROJECT, "namespace": argo.namespace},
        "spec": {
            "sourceRepos": [],
            "destinations": [{"server": CLUSTER_SERVER, "namespace": EXTERNAL_NAMESPACE}],
            "namespaceResourceWhitelist": [{"group": "", "kind": "ConfigMap"}],
            "clusterResourceBlacklist": [{"group": "*", "kind": "*"}],
        },
    })

    def app_project():
        project = json.loads(argo.control("get", "appproject", EXTERNAL_PROJECT, "-o", "json"))
        return project["metadata"]["resourceVersion"], project["spec"]

    before = app_project()
    assert not before[1].get("sourceRepos"), "The external fixture unexpectedly permits a source"

    def scoped_policy(sources=(), project_actions=()):
        argo.policy(
            origin, sources, project=EXTERNAL_PROJECT,
            applications=(EXTERNAL_NAMESPACE,), project_actions=project_actions,
        )

    scoped_policy()
    project = api("POST", "/projects", {"name": "External AppProject verification", "lifecycle_id": lifecycle}, 201)
    base = f"/projects/{project['id']}"
    api("PUT", base + "/package-repository", {
        "url_template": origin + "/test-package/{version}.zip", "auth_type": "noauth",
    })
    source = save_package_target(api, base, environment, instance, argo, EXTERNAL_PROJECT, EXTERNAL_NAMESPACE)["source_url"]
    releases = [api("POST", base + "/releases", {"version": version}, 201)["id"] for version in VERSIONS]

    def prepare(release):
        plan = api("POST", base + "/argocd/application-plan", {
            "release_id": release, "environment_id": environment,
        })
        assert not plan.get("app_project_to_create"), plan
        assert not plan.get("app_project_to_update"), plan
        assert not plan["create_namespace"], plan
        return plan

    scoped_policy((source,), ("get",))
    prepare(releases[0])
    argo.confirm_repository_absence(source, EXTERNAL_PROJECT)
    assert app_project() == before, "Deployment review modified the external AppProject"
    print("External AppProject review accepted empty sourceRepos before private repository registration.")

    for release, version, actions in zip(releases, VERSIONS, ((), ("get",)), strict=True):
        scoped_policy((source,), actions)
        plan = prepare(release)
        warnings = plan.get("warnings", [])
        unreadable = any("DurpDeploy could not read AppProject" in warning for warning in warnings)
        assert unreadable == (not actions), warnings
        deployment = submit(api, base, plan)
        if not actions:
            argo.confirm_repository_absence(source, EXTERNAL_PROJECT)
            assert not argo.control("get", "application", EXTERNAL_NAMESPACE, "--ignore-not-found", "-o", "name")
        approve_and_wait(api, deployment, "succeeded", fixture_db=fixture_db)
        argo.verify_workload(EXTERNAL_NAMESPACE, version)
        assert app_project() == before, "Deployment modified the external AppProject"
        permission = "with" if actions else "without"
        print(f"{deployment} deployed release {version} using the external AppProject {permission} projects,get.")


def main():
    os.umask(0o077)
    directory, binary, kubectl, cluster = sys.argv[1:]
    work = Path(directory)
    argos = [
        StockArgo(work, kubectl, cluster, "argocd-a", {name: name for name in NAMESPACES.values()}),
        StockArgo(work, kubectl, cluster, "argocd-b", {
            NAMESPACES["dev"]: "dd-stock-b-dev", EXTERNAL_NAMESPACE: EXTERNAL_NAMESPACE,
        }),
    ]
    gateway = argos[0].gateway
    cert, key = work / "fixture.pem", work / "fixture.key"
    with ExitStack() as cleanup:
        # Each instance owns its namespaces and port-forward. Join both before teardown.
        with ThreadPoolExecutor(max_workers=len(argos)) as pool:
            preparations = [
                pool.submit(argo.prepare, cert, cleanup.enter_context(ExitStack()))
                for argo in argos
            ]
            for preparation in preparations:
                preparation.result()
        assert argos[0].http.origin != argos[1].http.origin
        for argo, other in (argos, argos[::-1]):
            argo.http.json("GET", "/api/v1/clusters", token=other.token, expected=401)
        backend = local_port()
        proxy = tls_proxy(gateway, backend, cert, key)
        cleanup.callback(proxy.server_close)
        cleanup.callback(proxy.shutdown)
        origin = f"https://{gateway}:{proxy.server_port}"
        source = origin + "/argocd/sources/unregistered-stock-probe"
        argos[0].policy(origin, (source,))
        argos[0].confirm_repository_absence(source)
        verify(binary, work, backend, proxy, cert, argos)


if __name__ == "__main__":
    main()
