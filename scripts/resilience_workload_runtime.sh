#!/bin/sh
set -eu

# Only the real test runner supplies this namespace and its attempt label.
host=
case ${1:-} in
    --host=unix:///*) host=$1; shift ;;
    *) ;;
esac
if [ "${1:-}" = create ] || [ "${1:-}" = run ]; then
    attempt=0
    owned=0
    for arg in "$@"; do
        case $arg in
        --label=io.durpdeploy.attempt=*) attempt=1 ;;
        "--label=io.durpdeploy.namespace=docker:${DURPDEPLOY_CONTAINER_NAMESPACE:?}") owned=1 ;;
        *) ;;
        esac
    done
    if [ "$attempt" -eq 1 ]; then
        test "$owned" -eq 1
        case $DURPDEPLOY_CONTAINER_NAMESPACE in
            artifact-e2e-resilience-*) ;;
            *) exit 1 ;;
        esac
        command=$1
        shift
        set -- "$command" --cpus=0.25 --memory=128m --memory-swap=128m "$@"
    fi
fi
if [ -n "$host" ]; then set -- "$host" "$@"; fi
exec "${DURPDEPLOY_RESILIENCE_DOCKER:?}" "$@"
