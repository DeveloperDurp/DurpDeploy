# Deployment benchmark on Citadel

These medians measure deployment latency through the HTTPS API on December 6, 2026.
The baseline used server commit `653729a0b` and agent commit `2616824` with SQLite and rootless Podman.
Both server configurations used the same on-disk Podman store.
The standalone agent used the Podman socket in both configurations.

Neither configuration reached 2× for all nine deployment types.
The idle helper reduced median time for a single container script after idle by 13% to 29%.
When two projects submitted mixed deployments together, the helper increased the time until both finished by 6% to 7%.
Both demo agents finished the experiment with the helper disabled.

The local configuration used the server's local Podman CLI.
The socket configuration used an explicitly configured Unix socket.
The original measurements preceded container cleanup.
The clean-store measurements used the original executables after cleanup.

| Deployment | Local original (s) | Local clean store (s) | Socket original (s) | Socket clean store (s) |
| --- | ---: | ---: | ---: | ---: |
| Server Bash | 2.522 | 2.213 | 2.194 | 1.667 |
| Server Python | 2.478 | 2.381 | 1.949 | 1.736 |
| Server PowerShell | 2.621 | 2.555 | 2.608 | 1.962 |
| Server Ansible | 4.615 | 4.668 | 4.228 | 3.724 |
| Agent host Bash | 0.712 | 0.732 | 0.740 | 0.665 |
| Agent container Bash | 3.217 | 2.962 | 4.670 | 3.192 |
| Agent container Python | 3.645 | 2.944 | 3.722 | 3.183 |
| Agent container PowerShell | 4.167 | 3.417 | 4.501 | 3.469 |
| Mixed staging | 8.137 | 8.513 | 8.664 | 6.677 |

Each median uses five timed deployments after warmup.
The timer starts before submission and stops when the server reports success.
The benchmark checks the script output.
The mixed case transfers files through four steps across the server, agent host, and agent container.
The demo agent reported Bash for host execution.

Use the same releases, engine, agent, and baseline when comparing a change.
Divide baseline latency by candidate latency to calculate speedup.
A 2× speedup requires a candidate median at most half the baseline median.
See the [benchmark procedure](manual-e2e.md#deployment-speed-benchmark).

## Optimized execution without an idle helper

Both demos used the same optimized server and agent binaries.
The speedup columns compare each median with the original measurement on the same runtime.

| Deployment | Local (s) | Local speedup | Socket (s) | Socket speedup |
| --- | ---: | ---: | ---: | ---: |
| Server Bash | 1.280 | 1.97× | 0.934 | 2.35× |
| Server Python | 1.182 | 2.10× | 0.940 | 2.07× |
| Server PowerShell | 1.337 | 1.96× | 1.109 | 2.35× |
| Server Ansible | 2.410 | 1.91× | 1.734 | 2.44× |
| Agent host Bash | 0.328 | 2.17× | 0.347 | 2.13× |
| Agent container Bash | 1.909 | 1.69× | 1.772 | 2.63× |
| Agent container Python | 1.964 | 1.86× | 1.904 | 1.96× |
| Agent container PowerShell | 2.239 | 1.86× | 2.148 | 2.09× |
| Mixed staging | 5.383 | 1.51× | 4.688 | 1.85× |

Two local cases and seven socket cases reached 2× against the original baseline.
Against the clean-store baseline, two local cases and one socket case reached 2×.

## Experimental idle staging helper

The benchmark agent used build tag `idlehelperexperiment` and setting `DURPDEPLOY_AGENT_CONTAINER_IDLE_HELPER=true`.
The agent reserved one empty staging helper and assigned it to one container job.
It confirmed cleanup before preparing the next helper.
The standard agent build keeps the feature disabled.

The following randomized matrix used the same releases and completion checks as the original benchmark.
The matrix submitted the next deployment without waiting for a ready helper.

| Deployment | Local (s) | Local speedup | Socket (s) | Socket speedup |
| --- | ---: | ---: | ---: | ---: |
| Server Bash | 1.276 | 1.98× | 1.524 | 1.44× |
| Server Python | 1.265 | 1.96× | 1.625 | 1.20× |
| Server PowerShell | 1.498 | 1.75× | 1.955 | 1.33× |
| Server Ansible | 2.185 | 2.11× | 2.638 | 1.60× |
| Agent host Bash | 0.644 | 1.11× | 0.451 | 1.64× |
| Agent container Bash | 1.416 | 2.27× | 1.987 | 2.35× |
| Agent container Python | 1.456 | 2.50× | 2.276 | 1.64× |
| Agent container PowerShell | 1.686 | 2.47× | 2.219 | 2.03× |
| Mixed staging | 5.319 | 1.53× | 6.687 | 1.30× |

Four local cases and two socket cases reached 2× against the original baseline.
Against the clean-store baseline, four local cases and zero socket cases reached 2×.

### First job after idle and two-project bursts

A separate comparison used the same experimental image with the setting enabled and disabled.
Each setting had one warmup and five timed trials for each workload.
Each trial submitted a single deployment, followed by two projects submitting to the same agent.
Both projects used the same environment and separate deployment slots.
The burst timer included queueing and replacement helper preparation.

| Workload | Local single, off → on (s) | Local burst, off → on (s) | Socket single, off → on (s) | Socket burst, off → on (s) |
| --- | ---: | ---: | ---: | ---: |
| Agent Bash | 1.81 → 1.29 | 3.50 → 3.40 | 1.81 → 1.37 | 3.51 → 3.47 |
| Agent Python | 1.82 → 1.48 | 3.38 → 3.37 | 1.66 → 1.41 | 3.54 → 3.54 |
| Agent PowerShell | 2.09 → 1.64 | 4.09 → 4.10 | 2.03 → 1.76 | 3.94 → 4.22 |
| Mixed staging | 5.29 → 4.95 | 8.56 → 9.12 | 4.19 → 4.69 | 8.00 → 8.59 |

All 40 timed single deployments with the setting enabled consumed the verified ready helper.
Of 80 timed deployments in bursts with the setting enabled, 79 consumed a reserved helper.
One socket mixed deployment used normal setup.
All 119 reserved helper IDs were distinct.

The comparisons ran in blocks with opposite setting order on the two runtimes.
Host load can vary between blocks.
The client observed completion through the API at a 25 ms polling interval.
