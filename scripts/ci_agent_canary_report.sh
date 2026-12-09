#!/usr/bin/env bash
# Use GitLab job metadata in this job. Agent build artifacts are never downloaded.
set +x
set -euo pipefail
[[ ${CI_DEBUG_TRACE:-false} != true ]]
[[ ${GITLAB_CI:-} == true ]]
[[ ${CI_PIPELINE_ID:?} =~ ^[1-9][0-9]*$ && ${CI_COMMIT_SHA:?} =~ ^[0-9a-f]{40}$ ]]
: "${AGENT_CANARY_ISSUE_TOKEN:?Configure the protected agent-canary-report credential}"
api=https://gitlab.durp.info/api/v4
project=$api/projects/3

gitlab() {
  curl --disable --fail --silent --show-error --connect-timeout 10 \
    --max-time 30 --max-filesize 2097152 \
    --header @<(printf 'PRIVATE-TOKEN: %s\n' "$AGENT_CANARY_ISSUE_TOKEN") "$@"
}

jobs=$(gitlab "$project/pipelines/$CI_PIPELINE_ID/jobs?per_page=100")
jq -e 'type == "array" and length < 100' <<<"$jobs" >/dev/null
problem=0
author_id=
for lane in pinned main; do
  name="agent-canary-$lane"
  result=$(jq -r --arg name "$name" '
    [.[] | select(.name == $name) | .status]
    | if length == 1 and (.[0] | IN("success", "failed", "skipped", "canceled"))
      then .[0] else "missing or unresolved" end
  ' <<<"$jobs")
  if [[ $result == success ]]; then continue; fi
  problem=1
  title="Agent canary failed ($lane)"
  marker="<!-- durpdeploy-agent-canary:$lane -->"
  if [[ -z ${author_id:-} ]]; then
    author_id=$(gitlab "$api/user" | jq -er '.id | select(type == "number")')
    [[ $author_id =~ ^[1-9][0-9]*$ ]]
  fi
  issues=$(gitlab --get --data-urlencode "search=$title" \
    --data-urlencode 'in=title' --data-urlencode 'state=opened' \
    --data-urlencode "author_id=$author_id" \
    "$project/issues?per_page=100")
  iid=$(jq -er --arg marker "$marker" --arg title "$title" --argjson author "$author_id" '
    if type != "array" or length >= 100 then error("unbounded issue search") end
    | [.[] | select(.author.id == $author and .title == $title)
        | select((.description // "") | contains($marker)) | .iid]
    | if length == 0 then "" elif length == 1 and (.[0] | type == "number")
      then .[0] else error("duplicate or invalid canary issue") end
  ' <<<"$issues")
  if [[ -n $iid && ! $iid =~ ^[1-9][0-9]*$ ]]; then exit 1; fi
  printf -v description '%s\n\nThe `%s` agent canary returned `%s`.\n\n[Pipeline %s](https://gitlab.durp.info/durfy/apps/durpdeploy/-/pipelines/%s) tested application commit `%s`.\n' \
    "$marker" "$lane" "$result" "$CI_PIPELINE_ID" "$CI_PIPELINE_ID" "$CI_COMMIT_SHA"
  method=POST
  endpoint="$project/issues"
  if [[ -n $iid ]]; then
    method=PUT
    endpoint="$endpoint/$iid"
  fi
  jq -n --arg title "$title" --arg description "$description" \
    '{title:$title,description:$description}' | gitlab --request "$method" \
    --header 'Content-Type: application/json' --data-binary @- "$endpoint" >/dev/null
  printf 'Reported %s agent canary status: %s\n' "$lane" "$result"
done
exit "$problem"
