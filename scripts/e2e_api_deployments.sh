#!/usr/bin/env bash
# Both harnesses supply the authenticated API helpers and project fixtures.

api_fixture_id() {
    # For a release, check that unrelated steps did not enter the snapshot.
    python3 -c '
import json, sys
item = json.load(sys.stdin)
if not isinstance(item["id"], int) or item["id"] <= 0:
    sys.exit("FAIL: expected a positive API fixture ID")
if len(sys.argv) > 1:
    steps = json.loads(item["steps_json"])
    if [step["name"] for step in steps] != [sys.argv[1]]:
        sys.exit("FAIL: expected only " + sys.argv[1] + " in the release")
print(item["id"])
' "$@"
}

# A5–6: Snapshot the slow step only in v1. Later deployments must not sleep.
create_api_test_releases() {
    local project="$BASE/api/v1/projects/$API_PROJECT_ID" streamer
    API_LONG_STEP="{\"name\":\"long-step\",\"script_body\":\"sleep 10\",\"container_image\":\"$BASH_IMAGE\"}"
    API_STEP_ID=$(api_post "$API_LONG_STEP" "$project/steps" | api_fixture_id)
    API_RELEASE_ID=$(api_post '{"version":"v1"}' "$project/releases" | api_fixture_id long-step)

    streamer="{\"name\":\"streamer\",\"script_body\":\"for i in 1 2 3; do echo api-line-\$i; sleep 0.1; done\",\"container_image\":\"$BASH_IMAGE\"}"
    api_put "$streamer" "$project/steps/$API_STEP_ID" |
        python3 -c 'import json,sys; step=json.load(sys.stdin); assert step["id"] == int(sys.argv[1]) and step["name"] == "streamer"' "$API_STEP_ID"
    API_LOG_RELEASE_ID=$(api_post '{"version":"v2"}' "$project/releases" | api_fixture_id streamer)
    echo "  Step and release snapshots: OK ($API_RELEASE_ID, $API_LOG_RELEASE_ID)"
}

# A8: Require a complete replay from the successful streamer deployment.
check_api_log_replay() {
    API_LOG_DEP_ID=$(api_post "{\"release_id\":$API_LOG_RELEASE_ID,\"environment_id\":$API_ENV_ID}" \
        "$BASE/api/v1/projects/$API_PROJECT_ID/deployments" | api_fixture_id)
    wait_running_deployment "$API_LOG_DEP_ID" "$SUCCEEDED_STATUS" 30
    api_get --fail --show-error --max-time 5 \
        "$BASE/api/v1/deployments/$API_LOG_DEP_ID/logs/stream?format=ndjson" |
        python3 -c '
import json, sys
lines = [line for record in sys.stdin for line in json.loads(record)["line"].splitlines()]
if [line for line in lines if line.startswith("api-line-")] != ["api-line-1", "api-line-2", "api-line-3"]:
    sys.exit("FAIL: missing, duplicate, or out-of-order log lines")
'
    echo "  Log streaming (ndjson): OK"
}
