#!/usr/bin/env python3
"""Measure successful deployments through the populated demo's HTTPS API."""

import argparse
import http.client
import json
import os
from pathlib import Path
import ssl
import statistics
import subprocess
import time
import uuid
from urllib.parse import urlsplit


SCRIPTS = {
    "bash": 'echo deployment-benchmark-ok',
    "python3": 'print("deployment-benchmark-ok")',
    "pwsh": 'Write-Output deployment-benchmark-ok',
}
IMAGES = {
    "bash": "harbor.durp.info/dockerhub/library/bash:5.2",
    "python3": "harbor.durp.info/dockerhub/library/python:3.12-alpine",
    "pwsh": "harbor.durp.info/microsoft/powershell:latest",
}
MARKER = "deployment-benchmark-ok"
POLL = 0.025


class Demo:
    def __init__(self, directory):
        self.directory = directory
        origin = urlsplit((directory / "url").read_text().strip())
        if (
            origin.scheme != "https" or not origin.hostname or origin.username is not None
            or origin.path not in ("", "/") or origin.query or origin.fragment
        ):
            raise ValueError("The demo URL must be an HTTPS origin")
        self.url = f"https://{origin.netloc}"
        context = ssl.create_default_context(cafile=directory / "tls/cert.pem")
        context.verify_mode = ssl.CERT_REQUIRED
        context.check_hostname = True
        self.connection = http.client.HTTPSConnection(
            origin.hostname, origin.port, timeout=30, context=context,
        )
        self.token = self.cli(
            "tokens", "create", "--user", "admin@durp.info",
            "--name", "deployment-benchmark",
        )

    def close(self):
        self.connection.close()
        self.cli("tokens", "revoke", self.token[:12])

    def cli(self, *args):
        return subprocess.check_output(
            [self.directory / "bin/durpdeploy", *args], text=True,
            env={
                **os.environ,
                "DURPDEPLOY_DB": str(self.directory / "durpdeploy.db")
                + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_txlock=immediate",
                "DURPDEPLOY_SECRET_KEY": (self.directory / "secret-key").read_text().strip(),
            },
        ).strip()

    def api(self, path, payload=None):
        method = "GET" if payload is None else "POST"
        self.connection.request(
            method, "/api/v1/" + path,
            None if payload is None else json.dumps(payload), {
                "Authorization": f"Bearer {self.token}",
                "Content-Type": "application/json",
            },
        )
        response = self.connection.getresponse()
        body = response.read()
        if not 200 <= response.status < 300:
            raise RuntimeError(f"{method} {path}: {response.status} {body.decode()}")
        return json.loads(body) if body else None


def script_step(mode, interpreter, body=None):
    step = {
        "name": f"{mode} {interpreter}",
        "script_body": body or SCRIPTS[interpreter],
        "interpreter": interpreter,
        "execution_target": "local" if mode == "server" else "agent",
    }
    if mode == "server" or mode == "agent-container":
        step["container_image"] = IMAGES[interpreter]
    if mode != "server":
        step["agent_execution_mode"] = mode.removeprefix("agent-")
    return step


def positive_id(value):
    identifier = int(str(value))
    if identifier < 1:
        raise ValueError("Benchmark resource IDs must be positive integers")
    return identifier


def create_fixtures(demo, ansible_image, agent_id, agent_label):
    agent = demo.api(f"admin/agents/{agent_id}")["agent"]
    suffix = time.strftime("%Y%m%d-%H%M%S", time.gmtime())
    environment = positive_id(demo.api("environments", {"name": f"Deployment benchmark {suffix}"})["id"])
    demo.api(f"admin/agents/{agent_id}/environments", {"environment_id": environment})
    scenarios = {
        f"{mode}/{interpreter}": [script_step(mode, interpreter)]
        for mode in ("server", "agent-host", "agent-container")
        for interpreter in SCRIPTS
        if interpreter in (agent.get("interpreters") or []) or mode != "agent-host"
    }
    scenarios["mixed/staging"] = [
        script_step("server", "bash", 'set -e\nprintf stage > "$DURPDEPLOY_STAGE_DIR/input"'),
        script_step("agent-host", "bash", 'set -e\n'
                    'test "$(cat "$DURPDEPLOY_STAGE_DIR/input")" = stage\n'
                    'printf agent > "$DURPDEPLOY_STAGE_DIR/output"'),
        script_step("agent-container", "bash", 'set -e\n'
                    'test "$(cat "$DURPDEPLOY_STAGE_DIR/output")" = agent\n'
                    'printf container > "$DURPDEPLOY_STAGE_DIR/final"'),
        script_step("server", "bash", 'set -e\n'
                    'test "$(cat "$DURPDEPLOY_STAGE_DIR/final")" = container\n'
                    f'echo {MARKER}'),
    ]
    if ansible_image:
        scenarios["server/ansible"] = [{
            "name": "Ansible local",
            "kind": "ansible",
            "execution_target": "local",
            "container_image": ansible_image,
            "network_mode": "none",
            "ansible": {
                "connection": "local",
                "inventory": "all: {hosts: {localhost: {}}}",
                "playbook": "- hosts: localhost\n  connection: local\n"
                            "  gather_facts: false\n  tasks:\n"
                            f"    - ansible.builtin.debug: {{msg: {MARKER}}}\n",
            },
        }]
    fixtures = {}
    for name, steps in scenarios.items():
        title = f"Benchmark {name.replace('/', ' ')} {suffix}"
        project = positive_id(demo.api("projects", {"name": title})["id"])
        for step in steps:
            if step["execution_target"] == "agent":
                step["agent_selectors"] = [agent_label]
            demo.api(f"projects/{project}/steps", step)
        release = positive_id(demo.api(f"projects/{project}/releases", {"version": "benchmark-v1"})["id"])
        fixtures[name] = {"project": project, "release": release, "environment": environment}
    return fixtures


def load_fixtures(demo, fixture_file, ansible_image):
    fixtures = {
        name: {key: positive_id(case[key]) for key in ("project", "release", "environment")}
        for name, case in json.loads(fixture_file.read_text()).items()
    }
    if not ansible_image:
        return fixtures
    ansible = fixtures.get("server/ansible")
    if ansible is None:
        raise ValueError("Set --ansible-image when you first create the benchmark fixtures")
    release = demo.api(f"projects/{ansible['project']}/releases/{ansible['release']}")
    if json.loads(release["steps_json"])[0]["container_image"] != ansible_image:
        raise ValueError("Use the Ansible image from the saved benchmark release")
    return fixtures


def measure(demo, case):
    start = time.monotonic()
    result = demo.api(f"projects/{case['project']}/deployments", {
        "release_id": case["release"], "environment_id": case["environment"],
    })
    deployment = positive_id(result["id"])
    accepted = time.monotonic()
    while time.monotonic() - start < 90:
        status = demo.api(f"deployments/{deployment}/status")["status"]
        if status == "succeeded":
            elapsed = time.monotonic() - start
            logs = demo.api(f"deployments/{deployment}/logs")
            if not any(MARKER in entry["line"] for entry in logs):
                raise RuntimeError(f"Deployment {deployment} did not emit {MARKER}")
            return {
                "deployment": deployment,
                "url": f"{demo.url}/deployments/{deployment}",
                "elapsed_ms": round(elapsed * 1000, 2),
                "accepted_ms": round((accepted - start) * 1000, 2),
            }
        if status not in ("pending", "queued", "running", "verifying"):
            raise RuntimeError(f"Deployment {deployment} ended as {status}")
        time.sleep(POLL)
    raise TimeoutError(f"Deployment {deployment} did not finish within 90 seconds")


def run_benchmark(demo, output, fixtures, names, runs, warmups):
    if not names:
        raise ValueError("Select at least one benchmark case")
    samples = {name: [] for name in names}
    for round_index in range(-warmups, runs):
        offset = (round_index + warmups) % len(names)
        for name in names[offset:] + names[:offset]:
            sample = measure(demo, fixtures[name])
            if round_index < 0:
                continue
            samples[name].append(sample["elapsed_ms"])
            output.write(json.dumps({"case": name, "round": round_index + 1, **sample}) + "\n")
            output.flush()
            print(f"{name:24} {sample['elapsed_ms']:8.2f} ms {sample['url']}", flush=True)
    for name, values in sorted(samples.items()):
        print(f"{name:24} median {statistics.median(values):8.2f} ms (n={len(values)})")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("demo", type=Path)
    parser.add_argument("output", type=Path, help="New JSON Lines sample file")
    parser.add_argument("--runs", type=int, default=11)
    parser.add_argument("--warmups", type=int, default=2)
    parser.add_argument("--ansible-image")
    parser.add_argument("--agent", type=uuid.UUID, help="Paired agent labeled deployment-benchmark")
    parser.add_argument("--case", action="append", help="Run only the selected case")
    args = parser.parse_args()
    if args.runs < 1 or args.warmups < 0:
        parser.error("Use at least one run and a nonnegative warmup count")

    directory = args.demo.resolve()
    if args.agent is None:
        agent_id = str(uuid.UUID((directory / "agent.id").read_text().strip()))
        agent_label = "demo"
        fixture_file = directory / "deployment-benchmark-fixtures.json"
    else:
        agent_id = str(args.agent)
        agent_label = "deployment-benchmark"
        fixture_file = directory / f"deployment-benchmark-{agent_id}.json"
    demo = Demo(directory)
    try:
        with args.output.open("x") as output:
            if fixture_file.exists():
                fixtures = load_fixtures(demo, fixture_file, args.ansible_image)
            else:
                fixtures = create_fixtures(demo, args.ansible_image, agent_id, agent_label)
                fixture_file.write_text(json.dumps(fixtures, indent=2) + "\n")
            names = sorted(args.case or fixtures)
            run_benchmark(demo, output, fixtures, names, args.runs, args.warmups)
    finally:
        demo.close()


if __name__ == "__main__":
    main()
