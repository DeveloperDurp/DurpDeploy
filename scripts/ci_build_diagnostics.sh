#!/usr/bin/env bash
# Capture numeric job metadata without environment values or daemon logs.
set -euo pipefail
umask 077
[[ $# == 1 ]] || { echo 'usage: ci_build_diagnostics.sh before|success|failure' >&2; exit 2; }
case $1 in before|success|failure) phase=$1 ;; *) exit 2 ;; esac
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
report=$repo_root/artifacts/ci-build-diagnostics/$phase.txt
install -d -m 0755 "$(dirname "$report")"
install -m 0644 /dev/null "$report"
cgroup=/dev/null
while IFS=: read -r hierarchy controllers relative; do
    [[ $hierarchy == 0 && -z $controllers && $relative == /* ]] || continue
    for directory in "/sys/fs/cgroup$relative" /sys/fs/cgroup; do
        candidate=$(readlink -e "$directory") || continue
        [[ $candidate == /sys/fs/cgroup || $candidate == /sys/fs/cgroup/* ]] || continue
        if grep -Fxq "$$" "$candidate/cgroup.procs" 2>/dev/null; then
            cgroup=$candidate
            # Rootless setup moves the job shell out of the workload subtree.
            # The original build cgroup accounts for both children.
            if [[ ${CI_RUNTIME:-} == podman && $candidate == */durpdeploy-bootstrap &&
                  -d ${candidate%/*}/durpdeploy-rootless ]]; then
                cgroup=${candidate%/*}
            fi
            break
        fi
    done
    break
done < /proc/self/cgroup

{
    printf 'phase=%s\n' "$phase"
    # Compare the VM's aggregate CPU counters with this job's cgroup stalls.
    # Repeat the initial counters so long test logs retain both samples.
    before=$repo_root/artifacts/ci-build-diagnostics/before.txt
    if [[ $phase != before && -r $before ]]; then
        awk '/^host_cpu_(total|idle|iowait|steal)_ticks=[0-9]+$/ {print "before_" $0}' "$before"
    fi
    if [[ -r /proc/stat ]]; then
        awk '
            $1 == "cpu" && NF >= 9 {
                for (i = 2; i <= 9; i++) {
                    if ($i !~ /^[0-9]+$/) next
                    total += $i
                }
                # Guest time is already included in user and nice time.
                printf "host_cpu_total_ticks=%.0f\n", total
                print "host_cpu_idle_ticks=" $5
                print "host_cpu_iowait_ticks=" $6
                print "host_cpu_steal_ticks=" $9
            }
            $1 == "btime" && $2 ~ /^[0-9]+$/ {print "host_boot_epoch=" $2}
        ' /proc/stat
    fi
    for interface in eth0 docker0; do
        file=/sys/class/net/$interface/mtu
        printf '%s_mtu=' "$interface"
        if [[ -r $file ]]; then
            awk 'NF == 1 && $1 ~ /^[0-9]+$/ {print; found=1; exit}
                END {if (!found) print "unavailable"}' "$file"
        else printf 'unavailable\n'; fi
    done
    for metric in memory.current memory.peak memory.max; do
        file=$cgroup/$metric
        printf '%s=' "${metric//./_}"
        if [[ -r $file ]]; then
            awk 'NF == 1 && ($1 == "max" || $1 ~ /^[0-9]+$/) {print; found=1; exit}
                END {if (!found) print "unavailable"}' "$file"
        else printf 'unavailable\n'; fi
    done
    if [[ -r $cgroup/memory.events ]]; then
        awk 'NF == 2 && $1 ~ /^(low|high|max|oom|oom_kill|oom_group_kill|sock_throttled)$/ && $2 ~ /^[0-9]+$/ {
            print "memory_event_" $1 "=" $2
        }' "$cgroup/memory.events"
    fi
    if [[ -r $cgroup/cpu.stat ]]; then
        awk 'NF == 2 && $1 ~ /^(usage_usec|user_usec|system_usec|nr_periods|nr_throttled|throttled_usec|nr_bursts|burst_usec)$/ && $2 ~ /^[0-9]+$/ {
            print "cpu_" $1 "=" $2
        }' "$cgroup/cpu.stat"
    fi
    for resource in cpu io memory; do
        file=$cgroup/$resource.pressure
        if [[ -r $file ]]; then
            awk -v resource="$resource" '
                $1 ~ /^(some|full)$/ && $NF ~ /^total=[0-9]+$/ {
                    print resource "_pressure_" $1 "_usec=" substr($NF, 7)
                }' "$file"
        fi
    done
    if disk=$(LC_ALL=C timeout --kill-after=2s 3s df -Pk "${CI_BUILDS_DIR:-$repo_root}" 2>/dev/null); then
        printf '%s\n' "$disk" | awk 'NR == 2 && $2 ~ /^[0-9]+$/ && $4 ~ /^[0-9]+$/ {
            print "disk_total_kb=" $2; print "disk_available_kb=" $4
        }'
    else printf 'disk_available_kb=unavailable\n'; fi
} | tee "$report"
