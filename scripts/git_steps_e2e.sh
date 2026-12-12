#!/usr/bin/env bash
# Sourced by e2e_db_test.sh with an optional trusted Git fixture.
(
    [[ -n ${GIT_STEPS_FIXTURE_DIR:-} ]] || exit 0
    echo '=== Periodic Git step approval and release snapshot ==='
    fixture=$(realpath "$GIT_STEPS_FIXTURE_DIR")
    repo="$fixture/repo.git"
    remote=$(cat "$fixture/url")
    branch="e2e-$E2E_RUN_ID"
    checkout="$TMP/git-steps"
    git -C "$repo" -c core.hooksPath=/dev/null worktree add -q -b "$branch" "$checkout" approved
    trap 'git -C "$repo" worktree remove "$checkout"' EXIT

    project=$(api_post "{\"name\":\"e2e-git-steps-$E2E_RUN_ID\"}" "$BASE/api/v1/projects" \
        | python3 -c "$JSON_ID_EXPR")
    api="$BASE/api/v1/projects/$project"
    source_body=$(python3 -c '
import json,sys
print(json.dumps(dict(repository_url=sys.argv[1], branch=sys.argv[2])))
' "$remote" "$branch")
    [[ $(curl -sS -H "Authorization: Bearer $API_TOKEN" -H "$JSON_CONTENT_TYPE" -X PUT \
        -d "$source_body" -o /dev/null -w "$HTTP_CODE_FORMAT" "$api/steps/git-source") == 204 ]]

    wait_git_revision() {
        local sha=$1 status
        for _ in {1..90}; do
            status=$(api_get "$api/steps/git-source")
            if python3 -c 'import json,sys; sys.exit(json.load(sys.stdin).get("pending_sha") != sys.argv[1])' \
                "$sha" <<<"$status"; then
                return
            fi
            sleep 1
        done
        printf 'FAIL: periodic check did not stage %s: %s\n' "$sha" "$status" >&2
        return 1
    }
    preview_body() {
        local expected_sha=$1 operation=$2
        api_get "$api/steps/git-preview" | python3 -c '
import json,sys
preview=json.load(sys.stdin)
assert preview["commit_sha"] == sys.argv[1], preview
assert preview["requires_confirmation"] == (sys.argv[2] == "update"), preview
expected = {"add":["add","add"],"update":["update"]}[sys.argv[2]]
assert [change["action"] for change in preview["changes"]] == expected, preview
assert all(change.get("diff") for change in preview["changes"]), preview
print(json.dumps(dict(preview_token=preview["preview_token"])))
' "$expected_sha" "$operation"
    }

    sha=$(git -C "$checkout" rev-parse HEAD)
    wait_git_revision "$sha"
    api_get "$api/steps" | python3 -c 'import json,sys; assert json.load(sys.stdin)["total"] == 0'
    approval=$(preview_body "$sha" add)
    revision=$(api_post "$approval" "$api/steps/git-import" \
        | python3 -c 'import json,sys; print(json.load(sys.stdin)["steps_revision"])')
    create_release=$(python3 -c '
import json,sys
print(json.dumps(dict(version="git-approved", repository_url=sys.argv[3],
                      commit_sha=sys.argv[2], steps_revision=sys.argv[1])))
' "$revision" "$sha" "$remote")
    release=$(api_post "$create_release" "$api/releases" | python3 -c "$JSON_ID_EXPR")

    printf 'echo git-steps-later-edit\n' >"$checkout/.durpdeploy/scripts/first.sh"
    git -C "$checkout" -c user.name='DurpDeploy demo' -c user.email=demo@example.test \
        -c core.hooksPath=/dev/null commit -qam 'Update Git Bash'
    new_sha=$(git -C "$checkout" rev-parse HEAD)
    [[ $(api_post_code "" "$api/steps/git-check") == 202 ]]
    wait_git_revision "$new_sha"
    approval=$(preview_body "$new_sha" update)
    [[ $(api_post_code "$approval" "$api/steps/git-import") == 409 ]]
    confirmed=$(python3 -c '
import json,sys
body=json.loads(sys.argv[1]); body["confirm_replacement"]=True; print(json.dumps(body))
' "$approval")
    [[ $(api_post_code "$confirmed" "$api/steps/git-import") == 200 ]]
    curl -fsS -H "Authorization: Bearer $API_TOKEN" "$api/steps/git-export" \
        -o "$TMP/git-steps-export.zip"
    python3 - "$TMP/git-steps-export.zip" <<'PY'
import sys
import zipfile

with zipfile.ZipFile(sys.argv[1]) as archive:
    manifest = archive.read(".durpdeploy/steps.yaml")
    assert manifest.index(b"Git Bash") < manifest.index(b"Git Python"), manifest
    assert archive.read(".durpdeploy/steps/001/script.sh") == b"echo git-steps-later-edit\n"
PY
    stale_release=${create_release/git-approved/git-stale}
    [[ $(api_post_code "$stale_release" "$api/releases") == 409 ]]

    deployment=$(api_post "{\"release_id\":$release,\"environment_id\":$API_ENV_ID}" \
        "$api/deployments" | python3 -c "$JSON_ID_EXPR")
    wait_running_deployment "$deployment" succeeded 120
    api_get "$BASE/api/v1/deployments/$deployment/logs" | python3 -c '
import json,sys
lines=[entry["line"] for entry in sorted(json.load(sys.stdin), key=lambda entry: entry["id"])]
assert lines.index("git-steps-original-bash") < lines.index("git-steps-original-python"), lines
assert "git-steps-later-edit" not in lines, lines
'
    [[ $(curl_body "$BASE/projects/$project/releases/$release") == *"$sha"* ]]
    [[ $(curl_body "$BASE/deployments/$deployment") == *"$sha"* ]]
    printf '  Git steps: %s/projects/%s/steps-page\n' "$BASE" "$project"
    printf '  Git source status: %s\n' "$api/steps/git-source"
    printf '  Git export: %s\n' "$api/steps/git-export"
    printf '  Git branch: %s\n' "$branch"
    printf '  Git release: %s/projects/%s/releases/%s\n' "$BASE" "$project" "$release"
    printf '  Git deployment: %s/deployments/%s\n' "$BASE" "$deployment"
)
