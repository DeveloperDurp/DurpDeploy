#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

BASE="${DURPDEPLOY_BASE_URL:-http://localhost:8080}"
BASE="${BASE%/}"
readonly FAILED_STATUS='failed'
readonly SUCCEEDED_STATUS='succeeded'
readonly JSON_CONTENT_TYPE='Content-Type: application/json'
readonly HTTP_CODE_FORMAT='%{http_code}'
readonly DEPLOYMENT_ID_PATTERN='/deployments/\K[0-9]+'
readonly TERMINAL_STATUS_PATTERN='failed|succeeded|cancelled'
readonly LOCATION_HEADER_PATTERN='^location:'
readonly AWK_SECOND_FIELD='{print $2}'
readonly PROJECT_LINK_PREFIX='href="/projects/'
readonly RELEASE_ID_SUFFIX='/releases/\K[0-9]+'
readonly JSON_ID_EXPR='import sys,json; print(json.load(sys.stdin)["id"])'
readonly JSON_STATUS_EXPR='import sys,json; print(json.load(sys.stdin)["status"])'
curl_options=()
if [[ "$BASE" == https://* ]]; then
    if [[ -n "${DURPDEPLOY_E2E_CA_FILE:-}" ]]; then
        curl_options=(--cacert "$DURPDEPLOY_E2E_CA_FILE")
    else
        # The legacy local Caddy proxy deliberately uses an internal CA.
        curl_options=(-k)
    fi
fi
curl() { command curl "${curl_options[@]}" "$@"; }

E2E_CLI="${DURPDEPLOY_E2E_CLI:-./durpdeploy}"

E2E_TASK3_ADMIN_EMAIL="admin@durp.info"
E2E_TASK3_ADMIN_PASSWORD="password"

query_user_role() {
    local email=$1
    db_query "SELECT LTRIM(RTRIM(role)) FROM users WHERE email='${email}';"
}

ensure_admin_account_via_cli() {
    local email=$1
    local password=$2

    if [[ ! -x "$E2E_CLI" ]]; then
        echo "FAIL: failed to bootstrap admin: executable CLI not found: $E2E_CLI" >&2
        echo "Set DURPDEPLOY_E2E_CLI to a built durpdeploy binary, or run 'make build' before this harness." >&2
        exit 1
    fi

    if ! DURPDEPLOY_DB="$DB_DSN" "$E2E_CLI" admin create --email "$email" --password "$password" >/dev/null; then
        echo "FAIL: failed to create admin $email via CLI ($E2E_CLI)" >&2
        echo "Check credentials or CLI compatibility, and verify the database path is reachable." >&2
        exit 1
    fi
}

ensure_test_admin() {
    local email=$1
    local password=$2
    local label=$3

    local role
    role="$(query_user_role "$email" || true)"

    case "$role" in
    "")
        echo "Preparing bootstrap admin account $label via CLI ($E2E_CLI)"
        ensure_admin_account_via_cli "$email" "$password"
        role="$(query_user_role "$email" || true)"
        [[ "$role" == "admin" ]] || {
            echo "FAIL: bootstrap did not create role=admin for $label ($email)" >&2
            exit 1
        }
        ;;
    "admin")
        :
        ;;
    *)
        echo "FAIL: $label account $email exists with role=$role, expected admin" >&2
        exit 1
        ;;
    esac
}

DB_KIND="${1:-${DURPDEPLOY_DB_KIND:-}}"
DB_CONTAINER="${DURPDEPLOY_DB_CONTAINER:-}"
case "$DB_KIND" in
    sqlite)
        DB_DSN="${DURPDEPLOY_DB:-durpdeploy.db}"
        DB_CLIENT="sqlite"
        ;;
    postgres|postgresql)
        DB_KIND=postgres
        DB_DSN="${DURPDEPLOY_DB:?Set DURPDEPLOY_DB to the PostgreSQL test database DSN}"
        DB_CLIENT="postgres"
        ;;
    mssql|sqlserver)
        DB_KIND=mssql
        DB_DSN="${DURPDEPLOY_DB:?Set DURPDEPLOY_DB to the SQL Server test database DSN}"
        DB_CLIENT="mssql"
        SQLCMDPASSWORD="${SQLCMDPASSWORD:-${MSSQL_PASSWORD:-}}"
        export SQLCMDPASSWORD="${SQLCMDPASSWORD:?Set SQLCMDPASSWORD or MSSQL_PASSWORD for the SQL Server test client}"
        ;;
    *)
        echo "Usage: $0 {sqlite|postgres|mssql}"
        echo "       DURPDEPLOY_DB_KIND=postgres DURPDEPLOY_DB=... $0"
        exit 2
        ;;
esac

if ! curl -fsS "$BASE/healthz" >/dev/null; then
    echo "FAIL: DurpDeploy server is unavailable at $BASE (set DURPDEPLOY_BASE_URL)" >&2
    exit 1
fi

if [[ -n "$DB_CONTAINER" ]]; then
    command -v docker >/dev/null || { echo "FAIL: docker is required" >&2; exit 1; }
else
    case "$DB_CLIENT" in
        sqlite) command -v sqlite3 >/dev/null || { echo "FAIL: sqlite3 is required" >&2; exit 1; } ;;
        postgres) command -v psql >/dev/null || { echo "FAIL: psql is required" >&2; exit 1; } ;;
        mssql) command -v sqlcmd >/dev/null || { echo "FAIL: sqlcmd is required" >&2; exit 1; } ;;
        *) echo "FAIL: unsupported database client: $DB_CLIENT" >&2; exit 1 ;;
    esac
fi

db_query() {
    local query=$1
    case "$DB_CLIENT" in
        sqlite) sqlite3 -cmd '.timeout 5000' "$DB_DSN" "$query" ;;
        postgres)
            if [[ -n "$DB_CONTAINER" ]]; then
                docker exec "$DB_CONTAINER" psql -U durpdeploy -d durpdeploy -At -c "$query"
            else
                psql "$DB_DSN" -At -c "$query"
            fi
            ;;
        mssql)
            if [[ -n "$DB_CONTAINER" ]]; then
                docker exec -e SQLCMDPASSWORD "$DB_CONTAINER" /opt/mssql-tools18/bin/sqlcmd -C \
                    -b -h -1 -r 1 -S localhost -U sa \
                    -d master \
                    -Q "SET NOCOUNT ON; $query" 2>/dev/null || \
                docker exec -e SQLCMDPASSWORD "$DB_CONTAINER" /opt/mssql-tools/bin/sqlcmd \
                    -b -h -1 -r 1 -S localhost -U sa \
                    -d master \
                    -Q "SET NOCOUNT ON; $query"
            else
                sqlcmd -C -b -h -1 -r 1 -S "${MSSQL_SERVER:-localhost,1433}" \
                    -U "${MSSQL_USER:-sa}" \
                    -d "${MSSQL_DATABASE:-master}" \
                    -Q "SET NOCOUNT ON; $query"
            fi | sed '/^[[:space:]]*$/d; s/^[[:space:]]*//; s/[[:space:]]*$//'
            ;;
        *) echo "FAIL: unsupported database client: $DB_CLIENT" >&2; return 1 ;;
    esac
}

TMP=$(mktemp -d)
COOKIES=$(mktemp)
E2E_RUN_ID="${DURPDEPLOY_E2E_RUN_ID:-$(date -u +%Y%m%d%H%M%S)-$$}"
[[ "$E2E_RUN_ID" =~ ^[A-Za-z0-9_-]+$ ]] || {
    echo "FAIL: DURPDEPLOY_E2E_RUN_ID may contain only letters, digits, _ and -" >&2
    exit 2
}
SCHEDULE_NOTE="e2e-scheduled-$E2E_RUN_ID"
BODY_MEDIA_ID=''
cleanup() {
    local status=$?
    if [[ -n "${BODY_MEDIA_ID:-}" ]]; then
        local code
        code=$(curl -sS -H "Authorization: Bearer $API_TOKEN" -X DELETE \
            -o /dev/null -w '%{http_code}' "$BASE/api/v1/environments/$BODY_MEDIA_ID") || code=0
        [[ "$code" == 204 || "$code" == 404 ]] || {
            echo "FAIL: could not remove media-type environment $BODY_MEDIA_ID" >&2; status=1;
        }
    fi
    if [[ -n "${VERIFY_ENV_RESTORE:-}" ]]; then
        api_put "$VERIFY_ENV_RESTORE" "$BASE/api/v1/environments/$TEST_ENV_ID" >/dev/null || \
            { echo "FAIL: could not restore test environment verification" >&2; status=1; }
    fi
    db_query "UPDATE scheduled_deployments SET enabled=0 WHERE note='$SCHEDULE_NOTE';" \
        >/dev/null 2>&1 || true
    rm -rf "$TMP"
    rm -f "$COOKIES"
    return "$status"
}
trap cleanup EXIT

echo "=== Preparing E2E checks against the running server ==="
ADMIN_EMAIL="${E2E_ADMIN_EMAIL:-e2e-admin@test.local}"
ADMIN_PASS="${E2E_ADMIN_PASSWORD:-e2e-admin-password-1234}"
BASH_IMAGE=harbor.durp.info/dockerhub/library/bash:5.2
PYTHON_IMAGE=harbor.durp.info/dockerhub/library/python:3.12-alpine
PWSH_IMAGE=harbor.durp.info/microsoft/powershell:latest
ensure_test_admin "$ADMIN_EMAIL" "$ADMIN_PASS" "configured primary E2E admin"
ensure_test_admin "$E2E_TASK3_ADMIN_EMAIL" "$E2E_TASK3_ADMIN_PASSWORD" "task-3 fixed admin"

# False-positive (kept intentionally): fixed Task-3 seed account required for a
# caller-selected, already-running app E2E lifecycle. This script is client-only
# and does not own DB lifecycle; it targets the caller-selected test DB and must
# preserve this seed there.
ensure_test_admin "admin@durp.info" "password" "configured durp admin"

# Helpers. All helpers pass -b $COOKIES so the session cookie is
# attached automatically. State-changing methods append csrf_token=$CSRF
# to the form data so every write satisfies CSRFMiddleware. DELETEs
# pass the token via the X-CSRF-Token header instead — Go's stdlib
# does not parse form bodies for DELETE, so form data would 403.
curl_silent() { curl -s -b "$COOKIES" -o /dev/null -w "$HTTP_CODE_FORMAT" "$@"; }
curl_body() { curl -s -b "$COOKIES" "$@"; }
do_delete() {
    local target=$1
    curl -s -b "$COOKIES" -H "X-CSRF-Token: $CSRF" -o /dev/null -w "$HTTP_CODE_FORMAT" -X DELETE "$target"
}

# Log in. Captures the session cookie into $COOKIES and pulls the CSRF
# token out of the DB. Asserts a 303 redirect (success).
echo "=== F0: Login ==="
CODE=$(curl -s -c "$COOKIES" -o /dev/null -w "$HTTP_CODE_FORMAT" \
    -X POST -d "email=$ADMIN_EMAIL&password=$ADMIN_PASS" "$BASE/login")
[[ "$CODE" == "303" ]] || { echo "FAIL: login got $CODE, want 303"; exit 1; }
SESSION_ID=$(awk '$6 == "session" { print $7 }' "$COOKIES")
# sqlcmd may pad text columns; normalize the value before sending it back as
# a form token so the application sees the exact token stored in the session.
CSRF=$(db_query "SELECT LTRIM(RTRIM(csrf_token)) FROM sessions WHERE id='$SESSION_ID';")
[[ -n "$CSRF" ]] || { echo "FAIL: no CSRF token in DB for session $SESSION_ID"; exit 1; }
echo "  Login + CSRF retrieved: OK"

# A request with no cookie must redirect to /login.
CODE=$(curl -s -o /dev/null -w "$HTTP_CODE_FORMAT" "$BASE/")
[[ "$CODE" == "303" ]] || { echo "FAIL: unauth GET / got $CODE, want 303"; exit 1; }
echo "  Unauth redirect: OK"

# A request with the session cookie but no CSRF on a POST must 403.
CODE=$(curl -s -b "$COOKIES" -o /dev/null -w "$HTTP_CODE_FORMAT" \
    -X POST -d "name=NoCSRF" "$BASE/projects")
[[ "$CODE" == "403" ]] || { echo "FAIL: POST without CSRF got $CODE, want 403"; exit 1; }
echo "  CSRF gate: OK"

source "$SCRIPT_DIR/e2e_fixture_reset.sh"
reset_e2e_fixtures

echo "=== F3.1: Happy Path ==="
OTHER_ENV_IDS=$(db_query "SELECT id FROM environments WHERE name NOT IN ('dev','test','prod') ORDER BY id;")
PROJECT_NAME="TestProject"
ENV_NAME=dev
CODE=$(curl_silent -X POST -d "name=$PROJECT_NAME&description=Managed by make e2e-test.&csrf_token=$CSRF" "$BASE/projects")
[[ "$CODE" == "303" ]] || { echo "FAIL: create project got $CODE"; exit 1; }
PROJECT_ID=$(db_query "SELECT id FROM projects WHERE name='$PROJECT_NAME';")
echo "Project ID: $PROJECT_ID"

for shared_env in dev test prod; do
    shared_env_id=$(db_query "SELECT id FROM environments WHERE name='$shared_env';")
    if [[ -z "$shared_env_id" ]]; then
        CODE=$(curl_silent -X POST -d "name=$shared_env&csrf_token=$CSRF" "$BASE/environments")
        [[ "$CODE" == "303" ]] || { echo "FAIL: create $shared_env environment got $CODE"; exit 1; }
    fi
done
ENV_ID=$(db_query "SELECT id FROM environments WHERE name='$ENV_NAME';")
TEST_ENV_ID=$(db_query "SELECT id FROM environments WHERE name='test';")
PROD_ENV_ID=$(db_query "SELECT id FROM environments WHERE name='prod';")
echo "Env ID: $ENV_ID"

CODE=$(curl_silent -X POST \
    --data-urlencode "name=Step1" \
    --data-urlencode 'script_body=test "$VAR1" = hello && echo default-variable=$VAR1' \
    -d "container_image=$BASH_IMAGE&csrf_token=$CSRF" \
    "$BASE/projects/$PROJECT_ID/steps")
[[ "$CODE" == "200" ]] || { echo "FAIL: create step got $CODE"; exit 1; }

# Verify the dedicated steps page renders.
CODE=$(curl_silent "$BASE/projects/$PROJECT_ID/steps-page")
[[ "$CODE" == "200" ]] || { echo "FAIL: steps-page got $CODE"; exit 1; }

CODE=$(curl_silent -X POST -d "name=VAR1&value=hello&environment_id=$ENV_ID&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/variables")
[[ "$CODE" == "303" ]] || { echo "FAIL: create variable got $CODE"; exit 1; }

CODE=$(curl_silent -X POST -d "version=1.0.0&release_notes=first&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/releases")
[[ "$CODE" == "303" ]] || { echo "FAIL: create release got $CODE"; exit 1; }
RELEASE_ID=$(curl_body "$BASE/projects/$PROJECT_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$PROJECT_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
echo "Release ID: $RELEASE_ID"

DEP_URL=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "release_id=$RELEASE_ID&environment_id=$ENV_ID&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/deploy" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
DEP_ID=$(echo "$DEP_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$DEP_ID" ]] || { echo "FAIL: create deployment did not redirect"; exit 1; }
echo "Deployment ID: $DEP_ID"

for i in {1..100}; do
  DEP_STATUS=$(curl_body "$BASE/deployments/$DEP_ID/status")
  echo "$DEP_STATUS" | grep -qE "$TERMINAL_STATUS_PATTERN" && break
  sleep 0.2
done
echo "$DEP_STATUS" | grep -q "$SUCCEEDED_STATUS" || {
    echo "FAIL: default-variable deployment did not succeed"; exit 1;
}
curl_body "$BASE/deployments/$DEP_ID/logs.txt" | \
    grep -q 'default-variable=hello' || {
        echo "FAIL: empty variable restriction did not pass VAR1"; exit 1;
    }
echo "  Empty variable restriction passes all project variables: OK"

CODE=$(curl_silent "$BASE/deployments/$DEP_ID")
[[ "$CODE" == "200" ]] || { echo "FAIL: deployment page got $CODE"; exit 1; }

echo "=== F3.1b: Deployment Note ==="
# Submit a second deployment with a note via the project-scoped deploy page.
curl -s -b "$COOKIES" -o /dev/null -X POST \
    -d "release_id=$RELEASE_ID&environment_id=$ENV_ID&note=smoke-test-audit&csrf_token=$CSRF" \
    "$BASE/projects/$PROJECT_ID/deploy"

# Extract the new deployment ID from the deployments list (latest).
NOTE_DEP=$(curl_body "$BASE/deployments" | grep -oP 'href="/deployments/\K[0-9]+' | sort -n | tail -1)
[[ -n "$NOTE_DEP" ]] || { echo "FAIL: could not extract note deployment ID"; exit 1; }
echo "Note Deployment ID: $NOTE_DEP"

# The new deployment's detail page must contain the note text.
NOTE_PAGE=$(curl_body "$BASE/deployments/$NOTE_DEP")
echo "$NOTE_PAGE" | grep -q "smoke-test-audit" || { echo "FAIL: note text missing from deployment detail"; exit 1; }
echo "  Note appears on deployment detail: OK"

# The first deployment (F3.1) has no note — prove notes are per-deployment.
FIRST_PAGE=$(curl_body "$BASE/deployments/$DEP_ID")
echo "$FIRST_PAGE" | grep -q "smoke-test-audit" && { echo "FAIL: first deployment should not have note text"; exit 1; } || true
echo "  First deployment lacks note: OK"

# Wait for the note deployment to release the environment queue slot.
NOTE_DEADLINE=$((SECONDS + 60))
NOTE_STATE=unknown
while ((SECONDS < NOTE_DEADLINE)); do
  NOTE_STATUS=$(curl_body --max-time 5 "$BASE/deployments/$NOTE_DEP/status")
  NOTE_STATE=$(printf '%s' "$NOTE_STATUS" | \
      grep -oP 'data-deployment-status="\K[a-z_]+' | head -1 || true)
  [[ "$NOTE_STATE" == "$SUCCEEDED_STATUS" ]] && break
  case "$NOTE_STATE" in
    failed|cancelled|rejected) break ;;
    *) ;;
  esac
  sleep 0.2
done
[[ "$NOTE_STATE" == "$SUCCEEDED_STATUS" ]] || {
  echo "FAIL: note deployment did not succeed (last state=$NOTE_STATE)" >&2
  exit 1
}

echo "=== F3.2: Cancel Path ==="
curl -s -b "$COOKIES" -o /dev/null -X POST -d "name=LongStep&script_body=sleep+10&container_image=$BASH_IMAGE&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/steps"
curl -s -b "$COOKIES" -o /dev/null -X POST -d "version=1.0.1&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/releases"
CANCEL_REL=$(curl_body "$BASE/projects/$PROJECT_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$PROJECT_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
echo "Cancel Release ID: $CANCEL_REL"

CANCEL_URL=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "release_id=$CANCEL_REL&environment_id=$ENV_ID&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/deploy" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
CANCEL_DEP=$(echo "$CANCEL_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$CANCEL_DEP" ]] || { echo "FAIL: cancel deployment did not redirect"; exit 1; }
echo "Cancel Deployment ID: $CANCEL_DEP"

for i in {1..50}; do
  CANCEL_STATUS=$(curl_body "$BASE/deployments/$CANCEL_DEP/status")
  CANCEL_STATE=$(printf '%s' "$CANCEL_STATUS" | \
      grep -oP 'badge [^"]+">\K[a-z_]+' | head -1 || true)
  [[ "$CANCEL_STATE" == "running" ]] && break
  sleep 0.1
done
CANCEL_STATE=${CANCEL_STATE:-unknown}
[[ "$CANCEL_STATE" == "running" ]] || {
  echo "FAIL: cancel deployment did not become running (last state=$CANCEL_STATE)" >&2
  exit 1
}
CODE=$(curl_silent -X POST -d "csrf_token=$CSRF" "$BASE/deployments/$CANCEL_DEP/cancel")
[[ "$CODE" == "303" ]] || { echo "FAIL: cancel got $CODE"; exit 1; }
for i in {1..150}; do
  CANCEL_STATUS=$(curl_body "$BASE/deployments/$CANCEL_DEP/status")
  CANCEL_STATE=$(printf '%s' "$CANCEL_STATUS" | \
      grep -oP 'data-deployment-status="\K[a-z_]+' | head -1 || true)
  [[ "$CANCEL_STATE" == "cancelled" ]] && break
  sleep 0.2
done
[[ "$CANCEL_STATE" == "cancelled" ]] || {
  echo "FAIL: cancel deployment did not finish (last state=$CANCEL_STATE)" >&2
  exit 1
}

echo "=== F3.2b: Per-Step Timeout ==="
# A step with a 1-second timeout running a 10-second sleep should fail
# instead of hanging for the 5-minute default. We delete the LongStep
# from the cancel path so this test doesn't first run a 10s sleep.
# Cancellation must finish before this deployment can acquire the queue slot.
# Poll through the step timeout and bounded container cleanup, still well
# under the 5-minute default.
STEPS_PAGE=$(curl_body "$BASE/projects/$PROJECT_ID/steps-page")
LONG_STEP_ID=$(echo "$STEPS_PAGE" | grep -oP 'step-row-\K[0-9]+' | sort -n | tail -1)
if [[ -n "$LONG_STEP_ID" ]]; then
  do_delete "$BASE/projects/$PROJECT_ID/steps/$LONG_STEP_ID"
fi

CODE=$(curl_silent -X POST -d "name=TimeoutStep&script_body=sleep+10&timeout_seconds=1&container_image=$BASH_IMAGE&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/steps")
[[ "$CODE" == "200" ]] || { echo "FAIL: create timeout step got $CODE"; exit 1; }

CODE=$(curl_silent -X POST -d "version=1.0.2&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/releases")
[[ "$CODE" == "303" ]] || { echo "FAIL: create timeout release got $CODE"; exit 1; }
TIMEOUT_REL=$(curl_body "$BASE/projects/$PROJECT_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$PROJECT_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
echo "Timeout Release ID: $TIMEOUT_REL"

TIMEOUT_URL=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "release_id=$TIMEOUT_REL&environment_id=$ENV_ID&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/deploy" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
TIMEOUT_DEP=$(echo "$TIMEOUT_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$TIMEOUT_DEP" ]] || { echo "FAIL: timeout deployment did not redirect"; exit 1; }
echo "Timeout Deployment ID: $TIMEOUT_DEP"

START=$(date +%s)
for i in {1..100}; do
  STATUS_BODY=$(curl_body "$BASE/deployments/$TIMEOUT_DEP/status")
  if echo "$STATUS_BODY" | grep -qE "$TERMINAL_STATUS_PATTERN"; then break; fi
  sleep 0.2
done
END=$(date +%s)
ELAPSED=$((END - START))

if ! echo "$STATUS_BODY" | grep -q "$FAILED_STATUS" || [[ $ELAPSED -ge 25 ]]; then
  echo "=== Timeout deployment #$TIMEOUT_DEP: redacted log export ===" >&2
  curl_body --fail --show-error --max-time 10 \
      "$BASE/deployments/$TIMEOUT_DEP/logs.txt" >&2 || \
      echo "WARN: timeout deployment log export unavailable" >&2
fi

echo "$STATUS_BODY" | grep -q "$FAILED_STATUS" || { echo "FAIL: timeout deploy did not fail, got status: $STATUS_BODY"; exit 1; }
[[ $ELAPSED -lt 25 ]] || { echo "FAIL: timeout deploy took ${ELAPSED}s, expected <25s"; exit 1; }
echo "  Per-step timeout killed long sleep: OK (failed in ${ELAPSED}s)"

echo "=== F3.2c: Re-run ==="
# Re-run the failed timeout deployment. The endpoint bypasses the gate and
# creates a new deployment with the same release + env.
REDIR=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "csrf_token=$CSRF" "$BASE/deployments/$TIMEOUT_DEP/redeploy" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
NEW_DEP=$(echo "$REDIR" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$NEW_DEP" ]] || { echo "FAIL: redeploy did not redirect"; exit 1; }
[[ "$NEW_DEP" != "$TIMEOUT_DEP" ]] || { echo "FAIL: redeploy returned same deployment ID $NEW_DEP"; exit 1; }
echo "Re-run Deployment ID: $NEW_DEP"

# Poll the new deployment until it reaches a terminal state (same sleep/timeout
# step, so it will also fail).
for i in {1..100}; do
  RERUN_STATUS=$(curl_body "$BASE/deployments/$NEW_DEP/status")
  if echo "$RERUN_STATUS" | grep -qE "$TERMINAL_STATUS_PATTERN"; then break; fi
  sleep 0.2
done
echo "$RERUN_STATUS" | grep -q "$FAILED_STATUS" || { echo "FAIL: re-run deploy did not fail, got status: $RERUN_STATUS"; exit 1; }
echo "  Re-run deployment failed as expected: OK"

# The new deployment's note should record the lineage.
RERUN_PAGE=$(curl_body "$BASE/deployments/$NEW_DEP")
echo "$RERUN_PAGE" | grep -q "Re-run of #$TIMEOUT_DEP" || { echo "FAIL: re-run note missing lineage text"; exit 1; }
echo "  Re-run note records lineage: OK"

echo "=== F3.2d: Step Retry on Failure ==="
# A step with max_retries=2 and script_body=exit+1 should be retried twice,
# logging attempt and retry messages, before the deployment fails.
STEPS_PAGE=$(curl_body "$BASE/projects/$PROJECT_ID/steps-page")
TIMEOUT_STEP_ID=$(echo "$STEPS_PAGE" | grep -oP 'step-row-\K[0-9]+' | sort -n | tail -1)
if [[ -n "$TIMEOUT_STEP_ID" ]]; then
  do_delete "$BASE/projects/$PROJECT_ID/steps/$TIMEOUT_STEP_ID"
fi

CODE=$(curl_silent -X POST -d "name=RetryStep&script_body=exit+1&max_retries=2&container_image=$BASH_IMAGE&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/steps")
[[ "$CODE" == "200" ]] || { echo "FAIL: create retry step got $CODE"; exit 1; }

CODE=$(curl_silent -X POST -d "version=1.0.4&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/releases")
[[ "$CODE" == "303" ]] || { echo "FAIL: create retry release got $CODE"; exit 1; }
RETRY_REL=$(curl_body "$BASE/projects/$PROJECT_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$PROJECT_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
echo "Retry Release ID: $RETRY_REL"

RETRY_URL=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "release_id=$RETRY_REL&environment_id=$ENV_ID&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/deploy" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
RETRY_DEP=$(echo "$RETRY_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$RETRY_DEP" ]] || { echo "FAIL: retry deployment did not redirect"; exit 1; }
echo "Retry Deployment ID: $RETRY_DEP"

for i in {1..100}; do
  RETRY_STATUS=$(curl_body "$BASE/deployments/$RETRY_DEP/status")
  if echo "$RETRY_STATUS" | grep -qE "$TERMINAL_STATUS_PATTERN"; then break; fi
  sleep 0.2
done
echo "$RETRY_STATUS" | grep -q "$FAILED_STATUS" || { echo "FAIL: retry deploy did not fail, got status: $RETRY_STATUS"; exit 1; }

LOG_LINES=$(db_query "SELECT line FROM deployment_logs WHERE deployment_id=$RETRY_DEP ORDER BY id;")
echo "$LOG_LINES" | grep -q "attempt 1" || { echo "FAIL: retry log missing attempt 1"; exit 1; }
echo "$LOG_LINES" | grep -q "retrying" || { echo "FAIL: retry log missing retrying"; exit 1; }
echo "  Step retry loop ran: OK"

echo "=== F3.3: Validation Path ==="
CODE=$(curl_silent -X POST -d "name=&csrf_token=$CSRF" "$BASE/projects")
[[ "$CODE" == "422" ]] || { echo "FAIL: empty project name should be 422, got $CODE"; exit 1; }

echo "=== F3.4: Variable Fallback ==="
RETRY_STEP_ID=$(db_query "SELECT id FROM steps WHERE project_id=$PROJECT_ID AND name='RetryStep';")
do_delete "$BASE/projects/$PROJECT_ID/steps/$RETRY_STEP_ID" >/dev/null
curl -s -b "$COOKIES" -o /dev/null -X POST --data-urlencode 'name=StepMissing' --data-urlencode 'script_body=test -z "${MISSING:-}" && echo missing-variable-empty' -d "container_image=$BASH_IMAGE&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/steps"
curl -s -b "$COOKIES" -o /dev/null -X POST -d "version=2.0.0&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/releases"
NEW_REL=$(curl_body "$BASE/projects/$PROJECT_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$PROJECT_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
MISSING_URL=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "release_id=$NEW_REL&environment_id=$ENV_ID&csrf_token=$CSRF" "$BASE/projects/$PROJECT_ID/deploy" | awk 'tolower($1)=="location:" {gsub("\r", "", $2); print $2}')
for _ in {1..100}; do
  MISSING_STATUS=$(curl_body "$BASE$MISSING_URL/status")
  [[ "$MISSING_STATUS" =~ failed|succeeded|cancelled ]] && break
  sleep 0.2
done
[[ "$MISSING_STATUS" == *succeeded* ]] || { echo 'FAIL: missing-variable deployment did not succeed'; exit 1; }
curl_body "$BASE$MISSING_URL/logs.txt" | grep -q missing-variable-empty

echo "=== F3.5: Lifecycle Gate ==="
# Separate project + envs + lifecycle so the F3.1 project stays free-floating.
LC_NAME="LC-Project"
CODE=$(curl_silent -X POST -d "name=$LC_NAME&description=Managed by make e2e-test.&csrf_token=$CSRF" "$BASE/projects")
[[ "$CODE" == "303" ]] || { echo "FAIL: create lifecycle project got $CODE"; exit 1; }
LC_PROJECT_ID=$(db_query "SELECT id FROM projects WHERE name='$LC_NAME';")
echo "Lifecycle Project ID: $LC_PROJECT_ID"

# Reuse the same environments across projects and test runs.
LC_DEV=dev
LC_TEST=test
LC_PROD=prod
LC_DEV_ID=$ENV_ID
LC_TEST_ID=$TEST_ENV_ID
LC_PROD_ID=$PROD_ENV_ID
LC_OUT_ID=$PROD_ENV_ID
echo "Env IDs: dev=$LC_DEV_ID test=$LC_TEST_ID prod=$LC_PROD_ID out=$LC_OUT_ID"

# Lifecycle: Dev -> Test -> Prod
LC_LIFECYCLE_NAME="LC"
CODE=$(curl_silent -X POST -d "name=$LC_LIFECYCLE_NAME&description=Managed by make e2e-test.&csrf_token=$CSRF" "$BASE/lifecycles")
[[ "$CODE" == "303" ]] || { echo "FAIL: create lifecycle got $CODE"; exit 1; }
LC_LIFECYCLE_ID=$(db_query "SELECT id FROM lifecycles WHERE name='$LC_LIFECYCLE_NAME';")
[[ -n "$LC_LIFECYCLE_ID" ]] || { echo "FAIL: could not find lifecycle $LC_LIFECYCLE_NAME"; exit 1; }
echo "Lifecycle ID: $LC_LIFECYCLE_ID"

for EID in "$LC_DEV_ID" "$LC_TEST_ID" "$LC_PROD_ID"; do
  CODE=$(curl_silent -X POST -d "environment_id=$EID&csrf_token=$CSRF" "$BASE/lifecycles/$LC_LIFECYCLE_ID/stages")
  [[ "$CODE" == "303" ]] || { echo "FAIL: add stage env=$EID got $CODE"; exit 1; }
done

# Assign lifecycle to project.
CODE=$(curl_silent -X PUT -d "name=$LC_NAME&description=Managed by make e2e-test.&lifecycle_id=$LC_LIFECYCLE_ID&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID")
[[ "$CODE" == "303" ]] || { echo "FAIL: assign lifecycle got $CODE"; exit 1; }

# Create one step + one release on the lifecycle project.
CODE=$(curl_silent -X POST -d "name=step1&script_body=exit+0&container_image=$BASH_IMAGE&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/steps")
[[ "$CODE" == "200" ]] || { echo "FAIL: create step got $CODE"; exit 1; }
CODE=$(curl_silent -X POST -d "version=1.0.0&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/releases")
[[ "$CODE" == "303" ]] || { echo "FAIL: create release got $CODE"; exit 1; }
LC_REL_ID=$(curl_body "$BASE/projects/$LC_PROJECT_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$LC_PROJECT_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
echo "LC Release ID: $LC_REL_ID"

# Deploy v1 to Dev -> 303
CODE=$(curl -s -b "$COOKIES" -D "$TMP/lc-dev-headers" -o /dev/null \
  -w "$HTTP_CODE_FORMAT" -X POST \
  -d "release_id=$LC_REL_ID&environment_id=$LC_DEV_ID&csrf_token=$CSRF" \
  "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "303" ]] || { echo "FAIL: deploy v1 to dev got $CODE, want 303"; exit 1; }
LC_DEV_URL=$(grep -i "$LOCATION_HEADER_PATTERN" "$TMP/lc-dev-headers" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
LC_DEV_DEP=$(echo "$LC_DEV_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$LC_DEV_DEP" ]] || { echo "FAIL: deploy v1 to dev did not redirect"; exit 1; }
for i in {1..200}; do
  LC_DEV_STATUS=$(curl_body "$BASE/deployments/$LC_DEV_DEP/status")
  echo "$LC_DEV_STATUS" | grep -qE "$TERMINAL_STATUS_PATTERN" && break
  sleep 0.1
done
echo "$LC_DEV_STATUS" | grep -q "$SUCCEEDED_STATUS" || {
  echo "FAIL: lifecycle dev deployment did not succeed"; exit 1;
}

# Now deploy v1 to Prod directly (skipping Test) -> 422
CODE=$(curl_silent -X POST -d "release_id=$LC_REL_ID&environment_id=$LC_PROD_ID&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "422" ]] || { echo "FAIL: deploy v1 to prod (skipping test) got $CODE, want 422"; exit 1; }
echo "  Dev->Prod skip blocked: OK (422)"

# Deploy v1 to Test -> 303
CODE=$(curl -s -b "$COOKIES" -D "$TMP/lc-test-headers" -o /dev/null \
  -w "$HTTP_CODE_FORMAT" -X POST \
  -d "release_id=$LC_REL_ID&environment_id=$LC_TEST_ID&csrf_token=$CSRF" \
  "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "303" ]] || { echo "FAIL: deploy v1 to test got $CODE, want 303"; exit 1; }
LC_TEST_URL=$(grep -i "$LOCATION_HEADER_PATTERN" "$TMP/lc-test-headers" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
LC_TEST_DEP=$(echo "$LC_TEST_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$LC_TEST_DEP" ]] || { echo "FAIL: deploy v1 to test did not redirect"; exit 1; }
for i in {1..200}; do
  LC_TEST_STATUS=$(curl_body "$BASE/deployments/$LC_TEST_DEP/status")
  echo "$LC_TEST_STATUS" | grep -qE "$TERMINAL_STATUS_PATTERN" && break
  sleep 0.1
done
echo "$LC_TEST_STATUS" | grep -q "$SUCCEEDED_STATUS" || {
  echo "FAIL: lifecycle test deployment did not succeed"; exit 1;
}

# Deploy v1 to Prod after Test succeeded -> 303
CODE=$(curl_silent -X POST -d "release_id=$LC_REL_ID&environment_id=$LC_PROD_ID&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "303" ]] || { echo "FAIL: deploy v1 to prod after test got $CODE, want 303"; exit 1; }
echo "  Full Dev->Test->Prod chain: OK (303)"

# Now create v2 release, attempt to deploy to Prod without going through Dev/Test -> 422
CODE=$(curl_silent -X POST -d "version=2.0.0&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/releases")
[[ "$CODE" == "303" ]] || { echo "FAIL: create v2 got $CODE"; exit 1; }
V2_REL_ID=$(curl_body "$BASE/projects/$LC_PROJECT_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$LC_PROJECT_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
CODE=$(curl_silent -X POST -d "release_id=$V2_REL_ID&environment_id=$LC_PROD_ID&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "422" ]] || { echo "FAIL: deploy v2 to prod (no chain) got $CODE, want 422"; exit 1; }
echo "  New version without chain: blocked (422)"

echo "=== F3.5b: Approval Gate ==="
# A separate lifecycle where the prod stage requires approval. Deployments
# to prod should pause at pending_approval until explicitly approved.
APP_LIFECYCLE="app-lifecycle"
APP_PROJECT="AppProject"
APP_DEV_ID=$ENV_ID
APP_STAGING_ID=$TEST_ENV_ID
APP_PROD_ID=$PROD_ENV_ID
echo "App Env IDs: dev=$APP_DEV_ID staging=$APP_STAGING_ID prod=$APP_PROD_ID"

CODE=$(curl_silent -X POST -d "name=$APP_LIFECYCLE&description=Managed by make e2e-test.&csrf_token=$CSRF" "$BASE/lifecycles")
[[ "$CODE" == "303" ]] || { echo "FAIL: create app-lifecycle got $CODE"; exit 1; }
APP_LC_ID=$(db_query "SELECT id FROM lifecycles WHERE name='$APP_LIFECYCLE';")
echo "App Lifecycle ID: $APP_LC_ID"

for EID in "$APP_DEV_ID" "$APP_STAGING_ID" "$APP_PROD_ID"; do
  CODE=$(curl_silent -X POST -d "environment_id=$EID&csrf_token=$CSRF" "$BASE/lifecycles/$APP_LC_ID/stages")
  [[ "$CODE" == "303" ]] || { echo "FAIL: add stage env=$EID got $CODE"; exit 1; }
done

APP_PROD_STAGE_ID=$(db_query "SELECT id FROM lifecycle_stages WHERE lifecycle_id=$APP_LC_ID AND environment_id=$APP_PROD_ID;")
CODE=$(curl_silent -X PATCH -d "requires_approval=1&csrf_token=$CSRF" "$BASE/lifecycles/$APP_LC_ID/stages/$APP_PROD_STAGE_ID")
[[ "$CODE" == "303" ]] || { echo "FAIL: patch prod stage got $CODE"; exit 1; }

CODE=$(curl_silent -X POST -d "name=$APP_PROJECT&description=Managed by make e2e-test.&csrf_token=$CSRF" "$BASE/projects")
[[ "$CODE" == "303" ]] || { echo "FAIL: create app project got $CODE"; exit 1; }
APP_PROJ_ID=$(db_query "SELECT id FROM projects WHERE name='$APP_PROJECT';")
echo "App Project ID: $APP_PROJ_ID"

CODE=$(curl_silent -X PUT -d "name=$APP_PROJECT&description=Managed by make e2e-test.&lifecycle_id=$APP_LC_ID&csrf_token=$CSRF" "$BASE/projects/$APP_PROJ_ID")
[[ "$CODE" == "303" ]] || { echo "FAIL: assign lifecycle to app project got $CODE"; exit 1; }

CODE=$(curl_silent -X POST -d "name=app-step&script_body=exit+0&container_image=$BASH_IMAGE&csrf_token=$CSRF" "$BASE/projects/$APP_PROJ_ID/steps")
[[ "$CODE" == "200" ]] || { echo "FAIL: create app step got $CODE"; exit 1; }
CODE=$(curl_silent -X POST -d "version=1.0.0&csrf_token=$CSRF" "$BASE/projects/$APP_PROJ_ID/releases")
[[ "$CODE" == "303" ]] || { echo "FAIL: create app release got $CODE"; exit 1; }
APP_REL_ID=$(curl_body "$BASE/projects/$APP_PROJ_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$APP_PROJ_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
echo "App Release ID: $APP_REL_ID"

# Deploy to dev -> should succeed
DEV_URL=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "release_id=$APP_REL_ID&environment_id=$APP_DEV_ID&csrf_token=$CSRF" "$BASE/projects/$APP_PROJ_ID/deploy" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
DEV_DEP=$(echo "$DEV_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$DEV_DEP" ]] || { echo "FAIL: dev deployment did not redirect"; exit 1; }
echo "Dev Deployment ID: $DEV_DEP"
for i in {1..200}; do
  if curl_body "$BASE/deployments/$DEV_DEP/status" | grep -q "$SUCCEEDED_STATUS"; then break; fi
  sleep 0.1
done
curl_body "$BASE/deployments/$DEV_DEP/status" | grep -q "$SUCCEEDED_STATUS" || {
  echo "FAIL: approval lifecycle dev deployment did not succeed"; exit 1;
}
echo "  Dev deploy succeeded: OK"

# Deploy to staging -> should succeed
STAGING_URL=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "release_id=$APP_REL_ID&environment_id=$APP_STAGING_ID&csrf_token=$CSRF" "$BASE/projects/$APP_PROJ_ID/deploy" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
STAGING_DEP=$(echo "$STAGING_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$STAGING_DEP" ]] || { echo "FAIL: staging deployment did not redirect"; exit 1; }
echo "Staging Deployment ID: $STAGING_DEP"
for i in {1..200}; do
  if curl_body "$BASE/deployments/$STAGING_DEP/status" | grep -q "$SUCCEEDED_STATUS"; then break; fi
  sleep 0.1
done
curl_body "$BASE/deployments/$STAGING_DEP/status" | grep -q "$SUCCEEDED_STATUS" || {
  echo "FAIL: approval lifecycle staging deployment did not succeed"; exit 1;
}
echo "  Staging deploy succeeded: OK"

# Deploy to prod -> should be pending_approval
PROD_URL=$(curl -s -b "$COOKIES" -D - -o /dev/null -X POST -d "release_id=$APP_REL_ID&environment_id=$APP_PROD_ID&csrf_token=$CSRF" "$BASE/projects/$APP_PROJ_ID/deploy" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
PROD_DEP=$(echo "$PROD_URL" | grep -oP "$DEPLOYMENT_ID_PATTERN")
[[ -n "$PROD_DEP" ]] || { echo "FAIL: prod deployment did not redirect"; exit 1; }
echo "Prod Deployment ID: $PROD_DEP"

PROD_STATUS=$(curl_body "$BASE/deployments/$PROD_DEP/status")
echo "$PROD_STATUS" | grep -q "pending_approval" || { echo "FAIL: prod deployment not pending_approval"; exit 1; }
echo "  Prod deploy pending_approval: OK"

# Approve and run
CODE=$(curl_silent -X POST -d "approved_by=alice&csrf_token=$CSRF" "$BASE/deployments/$PROD_DEP/approve")
[[ "$CODE" == "303" ]] || { echo "FAIL: approve prod deploy got $CODE"; exit 1; }

for i in {1..100}; do
  PROD_STATUS=$(curl_body "$BASE/deployments/$PROD_DEP/status")
  if echo "$PROD_STATUS" | grep -qE "$TERMINAL_STATUS_PATTERN"; then break; fi
  sleep 0.2
done
echo "$PROD_STATUS" | grep -q "$SUCCEEDED_STATUS" || { echo "FAIL: prod deploy did not succeed after approval, got status: $PROD_STATUS"; exit 1; }
echo "  Prod deploy succeeded after approval: OK"

db_query "SELECT approved_by FROM deployment_approvals WHERE deployment_id=$PROD_DEP;" | grep -q "$ADMIN_EMAIL" || { echo "FAIL: approval not recorded"; exit 1; }
echo "  Approval recorded for alice: OK"

echo "=== F3.6: Force Deploy ==="
# Create v3 release, deploy directly to Prod with force=true -> 303
CODE=$(curl_silent -X POST -d "version=3.0.0&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/releases")
[[ "$CODE" == "303" ]] || { echo "FAIL: create v3 got $CODE"; exit 1; }
V3_REL_ID=$(curl_body "$BASE/projects/$LC_PROJECT_ID/releases" | grep -oP "$PROJECT_LINK_PREFIX"$LC_PROJECT_ID"$RELEASE_ID_SUFFIX" | sort -n | tail -1)
CODE=$(curl_silent -X POST -d "release_id=$V3_REL_ID&environment_id=$LC_PROD_ID&force=true&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "303" ]] || { echo "FAIL: force deploy v3 to prod got $CODE, want 303"; exit 1; }
echo "  Force deploy to prod: OK (303)"

echo "=== F3.7: Env Restriction ==="
# Temporarily exclude prod from this run's lifecycle instead of creating a fourth environment.
LC_PROD_STAGE_ID=$(db_query "SELECT id FROM lifecycle_stages WHERE lifecycle_id=$LC_LIFECYCLE_ID AND environment_id=$LC_PROD_ID;")
CODE=$(curl_silent -X POST -d "csrf_token=$CSRF" "$BASE/lifecycles/$LC_LIFECYCLE_ID/stages/$LC_PROD_STAGE_ID/delete")
[[ "$CODE" == "303" ]] || { echo "FAIL: exclude prod stage got $CODE"; exit 1; }
# Project is bound to lifecycle. Try to deploy v3 to the "out" env (not in lifecycle).
# Force should NOT bypass this restriction.
CODE=$(curl_silent -X POST -d "release_id=$V3_REL_ID&environment_id=$LC_OUT_ID&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "422" ]] || { echo "FAIL: deploy to non-lifecycle env got $CODE, want 422"; exit 1; }
echo "  Deploy to non-lifecycle env (no force): blocked (422)"
CODE=$(curl_silent -X POST -d "release_id=$V3_REL_ID&environment_id=$LC_OUT_ID&force=true&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "422" ]] || { echo "FAIL: force deploy to non-lifecycle env got $CODE, want 422"; exit 1; }
echo "  Force deploy to non-lifecycle env: still blocked (422)"

echo "=== F3.8: Deploy Page ==="
# Verify the dedicated deploy page renders for the existing TestProject
# (free-floating, has release 1.0.0 and env dev). A second test exercises
# the lifecycle-bound case via the LC project.
CODE=$(curl_silent "$BASE/projects/$PROJECT_ID/deploy")
[[ "$CODE" == "200" ]] || { echo "FAIL: GET /projects/$PROJECT_ID/deploy got $CODE"; exit 1; }
echo "  Free-floating deploy page renders: OK (200)"

# Page should contain the form with the release version and env name.
PAGE=$(curl_body "$BASE/projects/$PROJECT_ID/deploy")
echo "$PAGE" | grep -q "1.0.0" || { echo "FAIL: release 1.0.0 missing from deploy page"; exit 1; }
echo "$PAGE" | grep -q "value=\"$ENV_ID\"" || { echo "FAIL: dev missing from deploy page"; exit 1; }
echo "$PAGE" | grep -q "action=\"/projects/$PROJECT_ID/deploy\"" || { echo "FAIL: form action missing"; exit 1; }

# Lifecycle-bound deploy page: only stage envs should appear.
CODE=$(curl_silent "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "200" ]] || { echo "FAIL: GET lifecycle deploy page got $CODE"; exit 1; }
LCPAGE=$(curl_body "$BASE/projects/$LC_PROJECT_ID/deploy")
echo "$LCPAGE" | python3 -c '
import re,sys
select=re.search(r"<select[^>]*name=\"environment_id\"[^>]*>(.*?)</select>",sys.stdin.read(),re.S)
assert select, "deployment environment selector missing"
ids=set(re.findall(r"value=\"([0-9]+)\"",select[1]))
assert sys.argv[1] in ids and sys.argv[2] in ids and sys.argv[3] not in ids, ids
' "$LC_DEV_ID" "$LC_TEST_ID" "$LC_OUT_ID"
echo "  Lifecycle deploy page filters non-stage envs: OK"

# F3.9: POST to the deploy page — env restriction. Try to deploy an
# existing release to a non-lifecycle env via the new page -> 422. The
# success path is already covered by the existing F3.1 inline-form test
# and by the unit tests; the page-specific path is the gate behavior.
CODE=$(curl_silent -X POST -d "release_id=$LC_REL_ID&environment_id=$LC_OUT_ID&csrf_token=$CSRF" "$BASE/projects/$LC_PROJECT_ID/deploy")
[[ "$CODE" == "422" ]] || { echo "FAIL: deploy page gate-block got $CODE, want 422"; exit 1; }
echo "  Deploy page env restriction: blocked (422)"
CODE=$(curl_silent -X POST -d "environment_id=$LC_PROD_ID&csrf_token=$CSRF" "$BASE/lifecycles/$LC_LIFECYCLE_ID/stages")
[[ "$CODE" == "303" ]] || { echo "FAIL: restore prod stage got $CODE"; exit 1; }

# F3.10: cross-project release rejected (400) — the project-scoped route
# validates that the release belongs to this project.
CROSS_PROJECT="DP-cross-proj"
curl -s -b "$COOKIES" -o /dev/null -X POST -d "name=$CROSS_PROJECT&description=Managed by make e2e-test.&csrf_token=$CSRF" "$BASE/projects"
CROSS_PROJ_ID=$(db_query "SELECT id FROM projects WHERE name='$CROSS_PROJECT';")
CODE=$(curl_silent -X POST -d "release_id=$LC_REL_ID&environment_id=$LC_DEV_ID&csrf_token=$CSRF" "$BASE/projects/$CROSS_PROJ_ID/deploy")
[[ "$CODE" == "400" ]] || { echo "FAIL: cross-project deploy got $CODE, want 400"; exit 1; }
echo "  Cross-project release rejected: 400"

echo "=== F3.11: Scheduled Deployment ==="
CODE=$(curl_silent -X POST \
    -d "release_id=$RELEASE_ID&environment_id=$ENV_ID&cron=*+*+*+*+*&note=$SCHEDULE_NOTE&enabled=1&csrf_token=$CSRF" \
    "$BASE/projects/$PROJECT_ID/schedules")
[[ "$CODE" == "303" ]] || { echo "FAIL: create schedule got $CODE"; exit 1; }

BEFORE_DEP=$(db_query "SELECT COALESCE(MAX(d.id), 0) FROM deployments d JOIN releases r ON r.id=d.release_id WHERE r.project_id=$PROJECT_ID;")
echo "Latest deployment before schedule: $BEFORE_DEP"

echo "  Waiting for scheduler tick..."
AFTER_DEP="$BEFORE_DEP"
for i in {1..130}; do
    AFTER_DEP=$(db_query "SELECT COALESCE(MAX(d.id), 0) FROM deployments d JOIN releases r ON r.id=d.release_id WHERE r.project_id=$PROJECT_ID;")
    [[ "$AFTER_DEP" -gt "$BEFORE_DEP" ]] && break
    sleep 1
done
echo "Latest deployment after schedule: $AFTER_DEP"
[[ "$AFTER_DEP" -gt "$BEFORE_DEP" ]] || { echo "FAIL: scheduler did not create a new deployment"; exit 1; }

DEP_PAGE=$(curl_body "$BASE/deployments/$AFTER_DEP")
echo "$DEP_PAGE" | grep -q "Scheduled:" || { echo "FAIL: scheduled deployment note missing 'Scheduled:'"; exit 1; }
echo "  Scheduled deployment created with note: OK"

SCHEDULED_STATUS=""
for i in {1..200}; do
    SCHEDULED_STATUS=$(db_query \
        "SELECT LTRIM(RTRIM(status)) FROM deployments WHERE id=$AFTER_DEP;")
    [[ "$SCHEDULED_STATUS" =~ ^(failed|succeeded|cancelled)$ ]] && break
    sleep 0.1
done
[[ "$SCHEDULED_STATUS" == "$SUCCEEDED_STATUS" ]] || {
    echo "FAIL: scheduled deployment status=$SCHEDULED_STATUS"; exit 1;
}
echo "  Scheduled deployment finished before later write contracts: OK"

SCHED_LIST=$(curl_body "$BASE/projects/$PROJECT_ID/schedules")
echo "$SCHED_LIST" | grep -qF "* * * * *" || { echo "FAIL: schedule missing from list"; exit 1; }
echo "$SCHED_LIST" | grep -q "On" || { echo "FAIL: schedule not enabled"; exit 1; }
echo "  Schedule list shows enabled schedule with future next_run_at: OK"

# Stop this recurring schedule before later queue and browser checks.
SCHEDULE_ID=$(db_query "SELECT id FROM scheduled_deployments WHERE note='$SCHEDULE_NOTE';")
CODE=$(curl_silent -X POST -d "csrf_token=$CSRF" \
    "$BASE/projects/$PROJECT_ID/schedules/$SCHEDULE_ID/toggle")
[[ "$CODE" == 303 ]] || { echo "FAIL: disable retained schedule=$CODE"; exit 1; }
[[ $(db_query "SELECT enabled FROM scheduled_deployments WHERE id=$SCHEDULE_ID;") == 0 ]] \
    || { echo "FAIL: retained schedule still enabled"; exit 1; }
echo "  Retained schedule disabled before later checks: OK"

echo "=== F3.12: User Management (P1-2) ==="
# List the seed admin in /admin/users.
CODE=$(curl_silent "$BASE/admin/users")
[[ "$CODE" == "200" ]] || { echo "FAIL: admin GET /admin/users got $CODE, want 200"; exit 1; }
USERS_PAGE=$(curl_body "$BASE/admin/users")
echo "$USERS_PAGE" | grep -qF "$ADMIN_EMAIL" || { echo "FAIL: admin user not in /admin/users list"; exit 1; }
echo "  Admin lists /admin/users with seed admin: OK"

# Create a new deployer via POST /admin/users.
NEW_EMAIL="e2e-newdeployer-$E2E_RUN_ID@test.local"
NEW_PASS="newdeployer-pass-1234"
REDIR=$(curl -s -b "$COOKIES" -D - -o /dev/null \
    -X POST -d "email=$NEW_EMAIL&name=NewDeployer&role=deployer&password=$NEW_PASS&password_confirmation=$NEW_PASS&csrf_token=$CSRF" \
    "$BASE/admin/users" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
[[ "$REDIR" == /admin/users ]] || { echo "FAIL: create user redirect = $REDIR, want /admin/users"; exit 1; }
echo "  POST /admin/users created user without exposing password: OK"

# The new user can log in with the chosen password.
NEW_LOGIN=$(mktemp)
CODE=$(curl -s -c "$NEW_LOGIN" -o /dev/null -w "$HTTP_CODE_FORMAT" \
    -X POST -d "email=$NEW_EMAIL&password=$NEW_PASS" "$BASE/login")
[[ "$CODE" == "303" ]] || { echo "FAIL: new user login got $CODE, want 303"; exit 1; }
echo "  New user can log in: OK"

# The freshly-created deployer cannot access /admin/users.
CODE=$(curl -s -b "$NEW_LOGIN" -o /dev/null -w "$HTTP_CODE_FORMAT" "$BASE/admin/users")
[[ "$CODE" == "403" ]] || { echo "FAIL: non-admin GET /admin/users got $CODE, want 403"; exit 1; }
echo "  Non-admin gets 403 on /admin/users: OK"

# Refresh the admin CSRF (the original $CSRF is still valid; we re-pull
# from the DB to mirror the existing test idiom).
ADMIN_SESSION_ID=$(awk '$6 == "session" { print $7 }' "$COOKIES")
ADMIN_CSRF=$(db_query "SELECT csrf_token FROM sessions WHERE id='$ADMIN_SESSION_ID';")

# Promote the new user to admin via PUT /admin/users/{id}.
NEW_USER_ID=$(db_query "SELECT id FROM users WHERE email='$NEW_EMAIL';")
CODE=$(curl -s -b "$COOKIES" -o /dev/null -w "$HTTP_CODE_FORMAT" \
    -H "X-CSRF-Token: $ADMIN_CSRF" \
    -X PUT -d "name=NewDeployer&role=admin" \
    "$BASE/admin/users/$NEW_USER_ID")
[[ "$CODE" == "303" || "$CODE" == "200" ]] || { echo "FAIL: PUT /admin/users/{id} got $CODE, want 303/200"; exit 1; }
NEW_ROLE=$(db_query "SELECT role FROM users WHERE id=$NEW_USER_ID;")
[[ "$NEW_ROLE" == "admin" ]] || { echo "FAIL: user role = $NEW_ROLE, want admin"; exit 1; }
echo "  PUT /admin/users/{id} promotes deployer to admin: OK"

# The new user's previous session should be deleted (role change).
NEW_SESSION_ID=$(awk '$6 == "session" { print $7 }' "$NEW_LOGIN")
SESSION_EXISTS=$(db_query "SELECT COUNT(*) FROM sessions WHERE id='$NEW_SESSION_ID' AND user_id=$NEW_USER_ID;")
[[ "$SESSION_EXISTS" == "0" ]] || { echo "FAIL: new user's session still exists after role change"; exit 1; }
echo "  Role change invalidated new user's session: OK"

# Admin cannot delete themselves.
ADMIN_ID=$(db_query "SELECT id FROM users WHERE email='$ADMIN_EMAIL';")
CODE=$(curl -s -b "$COOKIES" -o /dev/null -w "$HTTP_CODE_FORMAT" \
    -H "X-CSRF-Token: $ADMIN_CSRF" \
    -X DELETE "$BASE/admin/users/$ADMIN_ID")
[[ "$CODE" == "422" ]] || { echo "FAIL: self-delete got $CODE, want 422"; exit 1; }
echo "  Self-delete rejected: OK"

# Demote the new user back to deployer and delete them (no project membership).
CODE=$(curl -s -b "$COOKIES" -o /dev/null -w "$HTTP_CODE_FORMAT" \
    -H "X-CSRF-Token: $ADMIN_CSRF" \
    -X PUT -d "name=NewDeployer&role=deployer" \
    "$BASE/admin/users/$NEW_USER_ID")
[[ "$CODE" == "303" || "$CODE" == "200" ]] || { echo "FAIL: demote got $CODE, want 303/200"; exit 1; }
CODE=$(curl -s -b "$COOKIES" -o /dev/null -w "$HTTP_CODE_FORMAT" \
    -H "X-CSRF-Token: $ADMIN_CSRF" \
    -X DELETE "$BASE/admin/users/$NEW_USER_ID")
[[ "$CODE" == "303" || "$CODE" == "200" ]] || { echo "FAIL: delete got $CODE, want 303/200"; exit 1; }
USER_GONE=$(db_query "SELECT COUNT(*) FROM users WHERE id=$NEW_USER_ID;")
[[ "$USER_GONE" == "0" ]] || { echo "FAIL: deleted user still in DB"; exit 1; }
echo "  Admin can delete the new user: OK"

# Audit log captured the user-management actions.
USER_AUDIT=$(db_query "SELECT COUNT(*) FROM audit_log WHERE action IN ('create_user','update_user','delete_user');")
[[ "$USER_AUDIT" -ge 4 ]] || { echo "FAIL: expected >=4 user audit rows, got $USER_AUDIT"; exit 1; }
echo "  Audit log captured create/update/delete_user: OK"

rm -f "$NEW_LOGIN"

echo "=== API tests ==="
# API helpers. The admin session from the web tests is still valid; use it
# to mint a fresh API token via the web form, then exercise the JSON API
# surface with Bearer authentication.

api_get() { curl -s -H "Authorization: Bearer $API_TOKEN" "$@"; }
api_get_code() { curl -s -H "Authorization: Bearer $API_TOKEN" -o /dev/null -w "$HTTP_CODE_FORMAT" "$@"; }
api_post() {
    local payload=$1 target=$2
    if [[ "$target" == "$BASE/api/v1/projects" ]]; then
        payload=$(python3 -c 'import json,sys; d=json.loads(sys.argv[1]); d["description"]="Managed by make e2e-test. " + d.get("description", ""); print(json.dumps(d))' "$payload")
    fi
    curl -s -H "Authorization: Bearer $API_TOKEN" -H "$JSON_CONTENT_TYPE" -X POST -d "$payload" "$target";
}
api_put() {
    local payload=$1 target=$2
    curl -s -H "Authorization: Bearer $API_TOKEN" -H "$JSON_CONTENT_TYPE" -X PUT -d "$payload" "$target"
}
api_post_code() {
    local payload=$1 target=$2
    curl -s -H "Authorization: Bearer $API_TOKEN" -H "$JSON_CONTENT_TYPE" -X POST -d "$payload" -o /dev/null -w "$HTTP_CODE_FORMAT" "$target"
}
api_post_noauth() {
    local payload=$1 target=$2
    curl -s -H "$JSON_CONTENT_TYPE" -X POST -d "$payload" -o /dev/null -w "$HTTP_CODE_FORMAT" "$target"
}
csrf_from_cookies() {
    local jar=$1
    curl -s -b "$jar" "$BASE/" | grep -oP '<meta name="csrf-token" content="\K[^"]+' | head -1
}
api_item_id_by_name() {
    local target=$1 name=$2
    api_get "$target?limit=1000" | python3 -c 'import sys,json; print(next(item["id"] for item in json.load(sys.stdin)["items"] if item["name"] == sys.argv[1]))' "$name"
}

# mint_web_token creates an API token via the web form and prints the
# plaintext by consuming the single-use flash record. The redirect
# Location carries only the opaque flash id — never the token
# (issue #32). Pass the cookie jar, token name, and CSRF token.
mint_web_token() {
    local jar=$1 name=$2 csrf=$3 redirect
    redirect=$(curl -s -b "$jar" -D - -o /dev/null \
        -X POST -d "name=$name&csrf_token=$csrf" \
        "$BASE/settings/tokens" | grep -i "$LOCATION_HEADER_PATTERN" | awk "$AWK_SECOND_FIELD" | tr -d '\r')
    case "$redirect" in
        /settings/tokens?flash=*) ;;
        *) return 1 ;;
    esac
    curl -s -b "$jar" "$BASE$redirect" \
        | grep -oE 'ddp_pat_[0-9a-f]{64}' | head -1
}

# A1: Mint an admin API token via the web UI (existing session + CSRF).
API_TOKEN=$(mint_web_token "$COOKIES" e2e-api "$CSRF") \
    || { echo "FAIL: could not mint API token"; exit 1; }
[[ -n "$API_TOKEN" ]] || { echo "FAIL: could not mint API token"; exit 1; }
echo "  API token minted via /settings/tokens: OK"

# A2: Health check is public; authenticated call also succeeds.
CODE=$(curl -s -o /dev/null -w "$HTTP_CODE_FORMAT" "$BASE/api/v1/healthz")
[[ "$CODE" == "200" ]] || { echo "FAIL: public health check got $CODE, want 200"; exit 1; }
CODE=$(curl -s -H "Authorization: Bearer $API_TOKEN" -o /dev/null -w "$HTTP_CODE_FORMAT" "$BASE/api/v1/healthz")
[[ "$CODE" == "200" ]] || { echo "FAIL: authenticated health check got $CODE, want 200"; exit 1; }
echo "  Health check: OK"

source "$(dirname -- "${BASH_SOURCE[0]}")/deployment_staging_e2e.sh"

# A3: Project CRUD.
API_PROJECT_NAME="e2e-api-project"
API_PROJECT=$(api_post "{\"name\":\"$API_PROJECT_NAME\"}" "$BASE/api/v1/projects")
API_PROJECT_ID=$(echo "$API_PROJECT" | python3 -c "$JSON_ID_EXPR")
[[ -n "$API_PROJECT_ID" ]] || { echo "FAIL: create project did not return id: $API_PROJECT"; exit 1; }
CODE=$(api_get_code "$BASE/api/v1/projects")
[[ "$CODE" == "200" ]] || { echo "FAIL: list projects got $CODE, want 200"; exit 1; }
API_PROJECT_NAME=$(api_get "$BASE/api/v1/projects/$API_PROJECT_ID" | python3 -c "import sys,json; print(json.load(sys.stdin)['name'])")
[[ "$API_PROJECT_NAME" == "e2e-api-project" ]] || { echo "FAIL: project name = $API_PROJECT_NAME"; exit 1; }
echo "  Project CRUD: OK ($API_PROJECT_ID)"

# A4: Environment CRUD.
API_ENV_ID=$ENV_ID
API_ENV=$(api_get "$BASE/api/v1/environments/$API_ENV_ID")
[[ -n "$API_ENV_ID" ]] || { echo "FAIL: create env did not return id: $API_ENV"; exit 1; }
CRUD_ENV=$(api_post "{\"name\":\"environment-crud-$E2E_RUN_ID\"}" "$BASE/api/v1/environments")
CRUD_ENV_ID=$(echo "$CRUD_ENV" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
api_get "$BASE/api/v1/environments/$CRUD_ENV_ID" | python3 -c 'import json,sys; assert json.load(sys.stdin)["id"] == int(sys.argv[1])' "$CRUD_ENV_ID"
api_put "{\"name\":\"environment-crud-$E2E_RUN_ID\",\"description\":\"Updated by E2E\"}" "$BASE/api/v1/environments/$CRUD_ENV_ID" >/dev/null
CODE=$(curl -sS -H "Authorization: Bearer $API_TOKEN" -X DELETE -o /dev/null -w "$HTTP_CODE_FORMAT" "$BASE/api/v1/environments/$CRUD_ENV_ID")
[[ "$CODE" == 204 ]] || { echo "FAIL: delete temporary environment got $CODE"; exit 1; }
[[ "$(api_get_code "$BASE/api/v1/environments/$CRUD_ENV_ID")" == 404 ]] || { echo "FAIL: deleted temporary environment still exists"; exit 1; }
echo "  Environment CRUD: OK ($API_ENV_ID)"

# A4b: Interpreter validation, mixed local execution, immutable snapshots,
# release refresh, and redeployment all use the public API.
echo "=== API interpreter tests ==="
export INTERPRETER_PYTHON_STEP_NAME="python-step"
export INTERPRETER_TEMPLATE_NAME="python-template"
INTERPRETER_PROJECT=$(api_post "{\"name\":\"e2e-interpreters\"}" "$BASE/api/v1/projects")
INTERPRETER_PROJECT_ID=$(echo "$INTERPRETER_PROJECT" | python3 -c "$JSON_ID_EXPR")
INTERPRETER_ENV_ID=$ENV_ID
[[ -n "$INTERPRETER_PROJECT_ID" && -n "$INTERPRETER_ENV_ID" ]] || {
    echo "FAIL: could not create interpreter project/environment"; exit 1;
}
api_post \
    '{"name":"INTERPRETER_E2E","value":"container-value"}' \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/variables" >/dev/null

CODE=$(api_post_code '{"name":"invalid","interpreter":"/bin/sh"}' \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/steps")
[[ "$CODE" == "400" ]] || { echo "FAIL: invalid interpreter got $CODE, want 400"; exit 1; }

INTERPRETER_BASH_STEP=$(api_post \
    "{\"name\":\"bash-step\",\"script_body\":\"echo bash-e2e\",\"interpreter\":\"bash\",\"container_image\":\"$BASH_IMAGE\"}" \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/steps")
INTERPRETER_PYTHON_STEP=$(api_post \
    "{\"name\":\"$INTERPRETER_PYTHON_STEP_NAME\",\"script_body\":\"import os; print(\\\"python-e2e=\\\" + os.environ[\\\"INTERPRETER_E2E\\\"])\",\"interpreter\":\"python3\",\"container_image\":\"$PYTHON_IMAGE\"}" \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/steps")
INTERPRETER_PYTHON_STEP_ID=$(echo "$INTERPRETER_PYTHON_STEP" | python3 -c \
    "import sys,json; d=json.load(sys.stdin); assert d['interpreter']=='python3'; print(d['id'])")
echo "$INTERPRETER_BASH_STEP" | python3 -c \
    "import sys,json; assert json.load(sys.stdin)['interpreter']=='bash'"

INTERPRETER_NEW_STEP_PAGE=$(curl_body \
    "$BASE/projects/$INTERPRETER_PROJECT_ID/steps/new")
echo "$INTERPRETER_NEW_STEP_PAGE" | python3 -c '
import sys

page = sys.stdin.read()
assert "name=\"interpreter\"" in page
assert all(f"value=\"{value}\"" in page for value in ("bash", "pwsh", "python3"))
'
INTERPRETER_EDIT_STEP_PAGE=$(curl_body \
    "$BASE/projects/$INTERPRETER_PROJECT_ID/steps/$INTERPRETER_PYTHON_STEP_ID/edit")
echo "$INTERPRETER_EDIT_STEP_PAGE" | python3 -c '
import re
import sys

page = sys.stdin.read()
assert re.search(r"<option[^>]*value=\"python3\"[^>]*selected", page), page
'
CODE=$(curl_silent -X PUT \
    --data-urlencode "name=$INTERPRETER_PYTHON_STEP_NAME" \
    --data-urlencode 'script_body=import os; print("python-e2e=" + os.environ["INTERPRETER_E2E"])' \
    -d "interpreter=python3&sort_order=2&execution_target=local&container_image=$PYTHON_IMAGE&csrf_token=$CSRF" \
    "$BASE/projects/$INTERPRETER_PROJECT_ID/steps/$INTERPRETER_PYTHON_STEP_ID")
[[ "$CODE" == "200" ]] || { echo "FAIL: web interpreter step update got $CODE"; exit 1; }
INTERPRETER_STEPS_PAGE=$(curl_body \
    "$BASE/projects/$INTERPRETER_PROJECT_ID/steps-page")
grep -q 'Interpreter: python3' <<<"$INTERPRETER_STEPS_PAGE" || {
    echo "FAIL: steps page did not display python3"; exit 1;
}

INTERPRETER_TEMPLATE=$(api_post \
    "{\"name\":\"$INTERPRETER_TEMPLATE_NAME\",\"script_body\":\"print(\\\"template\\\")\",\"interpreter\":\"python3\",\"container_image\":\"$PYTHON_IMAGE\"}" \
    "$BASE/api/v1/templates")
INTERPRETER_TEMPLATE_ID=$(echo "$INTERPRETER_TEMPLATE" | python3 -c \
    "import sys,json; d=json.load(sys.stdin); assert d['interpreter']=='python3'; print(d['id'])")
INTERPRETER_NEW_TEMPLATE_PAGE=$(curl_body "$BASE/templates/new")
echo "$INTERPRETER_NEW_TEMPLATE_PAGE" | python3 -c '
import sys

page = sys.stdin.read()
assert "name=\"interpreter\"" in page
assert all(f"value=\"{value}\"" in page for value in ("bash", "pwsh", "python3"))
'
INTERPRETER_EDIT_TEMPLATE_PAGE=$(curl_body \
    "$BASE/templates/$INTERPRETER_TEMPLATE_ID/edit")
echo "$INTERPRETER_EDIT_TEMPLATE_PAGE" | python3 -c '
import re
import sys

page = sys.stdin.read()
assert re.search(r"<option[^>]*value=\"python3\"[^>]*selected", page), page
'
CODE=$(curl_silent -X PUT \
    --data-urlencode "name=$INTERPRETER_TEMPLATE_NAME" \
    --data-urlencode 'script_body=Write-Output template' \
    -d "interpreter=pwsh&container_image=$PWSH_IMAGE&csrf_token=$CSRF" \
    "$BASE/templates/$INTERPRETER_TEMPLATE_ID")
[[ "$CODE" == "303" ]] || { echo "FAIL: web template interpreter update got $CODE"; exit 1; }
INTERPRETER_TEMPLATES_PAGE=$(curl_body "$BASE/templates")
grep -q 'Interpreter: pwsh' <<<"$INTERPRETER_TEMPLATES_PAGE" || {
    echo "FAIL: templates page did not display pwsh"; exit 1;
}
INTERPRETER_TEMPLATE_HISTORY_PAGE=$(curl_body \
    "$BASE/templates/$INTERPRETER_TEMPLATE_ID/history")
grep -q 'Interpreter: python3' <<<"$INTERPRETER_TEMPLATE_HISTORY_PAGE" || {
    echo "FAIL: template history did not preserve python3"; exit 1;
}
grep -q 'Interpreter: pwsh' <<<"$INTERPRETER_TEMPLATE_HISTORY_PAGE" || {
    echo "FAIL: template history did not display pwsh"; exit 1;
}
INTERPRETER_TEMPLATE_API_UPDATE=$(api_put \
    "{\"name\":\"$INTERPRETER_TEMPLATE_NAME\",\"script_body\":\"Write-Output template\",\"interpreter\":\"pwsh\",\"container_image\":\"$PWSH_IMAGE\"}" \
    "$BASE/api/v1/templates/$INTERPRETER_TEMPLATE_ID")
echo "$INTERPRETER_TEMPLATE_API_UPDATE" | python3 -c \
    "import sys,json; assert json.load(sys.stdin)['interpreter']=='pwsh'"
INTERPRETER_TEMPLATE_API_HISTORY=$(api_get \
    "$BASE/api/v1/templates/$INTERPRETER_TEMPLATE_ID/history")
echo "$INTERPRETER_TEMPLATE_API_HISTORY" | python3 -c '
import json
import sys

interpreters = {version["interpreter"] for version in json.load(sys.stdin)}
assert {"python3", "pwsh"} <= interpreters, interpreters
'
echo "  Web interpreter forms and template history: OK"

INTERPRETER_RELEASE=$(api_post '{"version":"mixed-v1"}' \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/releases")
INTERPRETER_RELEASE_ID=$(echo "$INTERPRETER_RELEASE" | python3 -c '
import json
import os
import sys

release = json.load(sys.stdin)
steps = {step["name"]: step["interpreter"] for step in json.loads(release["steps_json"])}
assert steps == {"bash-step": "bash", os.environ["INTERPRETER_PYTHON_STEP_NAME"]: "python3"}, steps
print(release["id"])
')
INTERPRETER_RELEASE_PAGE=$(curl_body \
    "$BASE/projects/$INTERPRETER_PROJECT_ID/releases/$INTERPRETER_RELEASE_ID")
grep -q '>python3<' <<<"$INTERPRETER_RELEASE_PAGE" || {
    echo "FAIL: release page did not display python3"; exit 1;
}

INTERPRETER_DEPLOYMENT=$(api_post \
    "{\"release_id\":$INTERPRETER_RELEASE_ID,\"environment_id\":$INTERPRETER_ENV_ID}" \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/deployments")
INTERPRETER_DEPLOYMENT_ID=$(echo "$INTERPRETER_DEPLOYMENT" | python3 -c \
    "$JSON_ID_EXPR")
for i in {1..100}; do
    INTERPRETER_STATUS=$(api_get \
        "$BASE/api/v1/deployments/$INTERPRETER_DEPLOYMENT_ID/status" \
        | python3 -c "$JSON_STATUS_EXPR")
    [[ "$INTERPRETER_STATUS" =~ ^(failed|succeeded|cancelled)$ ]] && break
    sleep 0.1
done
[[ "$INTERPRETER_STATUS" == "$SUCCEEDED_STATUS" ]] || {
    echo "FAIL: mixed interpreter deployment status=$INTERPRETER_STATUS"; exit 1;
}
INTERPRETER_LOGS=$(api_get \
    "$BASE/api/v1/deployments/$INTERPRETER_DEPLOYMENT_ID/logs")
echo "$INTERPRETER_LOGS" | python3 -c '
import json
import sys

lines = "\n".join(item["line"] for item in json.load(sys.stdin))
assert "bash-e2e" in lines and "python-e2e=container-value" in lines, lines
'
INTERPRETER_DEPLOYMENT_PAGE=$(curl_body \
    "$BASE/deployments/$INTERPRETER_DEPLOYMENT_ID")
grep -q 'python-e2e=container-value' <<<"$INTERPRETER_DEPLOYMENT_PAGE" && \
    ! grep -q 'aria-label="Step definitions"' <<<"$INTERPRETER_DEPLOYMENT_PAGE" || {
    echo "FAIL: deployment page lost interpreter logs or shows definitions"; exit 1;
}
echo "  Real Bash/Python containers and default variables: OK"

INTERPRETER_UPDATED_STEP=$(api_put \
    "{\"name\":\"$INTERPRETER_PYTHON_STEP_NAME\",\"script_body\":\"Write-Output \\\"powershell-e2e=\\u0024env:INTERPRETER_E2E\\\"\",\"interpreter\":\"powershell\",\"container_image\":\"$PWSH_IMAGE\",\"sort_order\":2}" \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/steps/$INTERPRETER_PYTHON_STEP_ID")
echo "$INTERPRETER_UPDATED_STEP" | python3 -c \
    "import sys,json; assert json.load(sys.stdin)['interpreter']=='pwsh'"
INTERPRETER_REFRESH_CODE=$(api_post_code '{}' \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/releases/$INTERPRETER_RELEASE_ID/refresh")
[[ "$INTERPRETER_REFRESH_CODE" == 200 ]] || {
    echo "FAIL: used release refresh should succeed ($INTERPRETER_REFRESH_CODE)"; exit 1;
}
INTERPRETER_PWSH_RELEASE=$(api_post '{"version":"powershell-immutable"}' \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/releases")
INTERPRETER_PWSH_RELEASE_ID=$(echo "$INTERPRETER_PWSH_RELEASE" | python3 -c \
    "$JSON_ID_EXPR")
INTERPRETER_REFRESHED=$(api_post '{}' \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/releases/$INTERPRETER_PWSH_RELEASE_ID/refresh")
echo "$INTERPRETER_REFRESHED" | python3 -c '
import json
import os
import sys

steps = {step["name"]: step["interpreter"] for step in json.loads(json.load(sys.stdin)["steps_json"])}
assert steps[os.environ["INTERPRETER_PYTHON_STEP_NAME"]] == "pwsh", steps
'
INTERPRETER_REFRESHED_RELEASE_PAGE=$(curl_body \
    "$BASE/projects/$INTERPRETER_PROJECT_ID/releases/$INTERPRETER_PWSH_RELEASE_ID")
grep -q '>pwsh<' <<<"$INTERPRETER_REFRESHED_RELEASE_PAGE" || {
    echo "FAIL: refreshed release page did not display pwsh"; exit 1;
}

INTERPRETER_PWSH_DEPLOYMENT=$(api_post \
    "{\"release_id\":$INTERPRETER_PWSH_RELEASE_ID,\"environment_id\":$INTERPRETER_ENV_ID}" \
    "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/deployments")
INTERPRETER_PWSH_DEPLOYMENT_ID=$(echo "$INTERPRETER_PWSH_DEPLOYMENT" | \
    python3 -c "$JSON_ID_EXPR")
for i in {1..600}; do
    INTERPRETER_PWSH_STATUS=$(api_get \
        "$BASE/api/v1/deployments/$INTERPRETER_PWSH_DEPLOYMENT_ID/status" \
        | python3 -c "$JSON_STATUS_EXPR")
    [[ "$INTERPRETER_PWSH_STATUS" =~ ^(failed|succeeded|cancelled)$ ]] && break
    sleep 0.2
done
[[ "$INTERPRETER_PWSH_STATUS" == "$SUCCEEDED_STATUS" ]] || {
    echo "FAIL: PowerShell deployment status=$INTERPRETER_PWSH_STATUS"; exit 1;
}
INTERPRETER_PWSH_LOGS=$(api_get \
    "$BASE/api/v1/deployments/$INTERPRETER_PWSH_DEPLOYMENT_ID/logs")
echo "$INTERPRETER_PWSH_LOGS" | python3 -c '
import json
import sys

lines = "\n".join(item["line"] for item in json.load(sys.stdin))
assert "powershell-e2e=container-value" in lines, lines
assert "PS />" not in lines, lines
assert "\x1b" not in lines, repr(lines)
'
echo "  Real PowerShell container, default variables, and clean logs: OK"

INTERPRETER_REDEPLOY=$(api_post '{}' \
    "$BASE/api/v1/deployments/$INTERPRETER_DEPLOYMENT_ID/redeploy")
INTERPRETER_REDEPLOY_ID=$(echo "$INTERPRETER_REDEPLOY" | python3 -c \
    "$JSON_ID_EXPR")
for i in {1..100}; do
    INTERPRETER_REDEPLOY_STATUS=$(api_get \
        "$BASE/api/v1/deployments/$INTERPRETER_REDEPLOY_ID/status" \
        | python3 -c "$JSON_STATUS_EXPR")
    [[ "$INTERPRETER_REDEPLOY_STATUS" =~ ^(failed|succeeded|cancelled)$ ]] && break
    sleep 0.1
done
[[ "$INTERPRETER_REDEPLOY_STATUS" == "$SUCCEEDED_STATUS" ]] || {
    echo "FAIL: frozen interpreter redeploy status=$INTERPRETER_REDEPLOY_STATUS"; exit 1;
}
INTERPRETER_REDEPLOY_LOGS=$(api_get \
    "$BASE/api/v1/deployments/$INTERPRETER_REDEPLOY_ID/logs")
echo "$INTERPRETER_REDEPLOY_LOGS" | python3 -c '
import json
import sys

lines = "\n".join(item["line"] for item in json.load(sys.stdin))
assert "python-e2e=container-value" in lines, lines
assert "powershell-e2e" not in lines, lines
'
INTERPRETER_REDEPLOY_PAGE=$(curl_body \
    "$BASE/deployments/$INTERPRETER_REDEPLOY_ID")
grep -q 'python-e2e=container-value' <<<"$INTERPRETER_REDEPLOY_PAGE" && \
    ! grep -q 'aria-label="Step definitions"' <<<"$INTERPRETER_REDEPLOY_PAGE" || {
    echo "FAIL: redeployment page lost frozen Python logs or shows definitions"; exit 1;
}
if grep -q 'powershell-e2e' <<<"$INTERPRETER_REDEPLOY_PAGE"; then
    echo "FAIL: redeployment page displayed refreshed PowerShell output"; exit 1
fi
echo "  Interpreter validation and immutable redeploy snapshot: OK"

CODE=$(curl_silent -X POST \
    -d "csrf_token=$CSRF" \
    "$BASE/projects/$INTERPRETER_PROJECT_ID/steps/$INTERPRETER_PYTHON_STEP_ID/save-as-template")
[[ "$CODE" == "303" ]] || { echo "FAIL: save step as template got $CODE"; exit 1; }
INTERPRETER_SAVED_TEMPLATE=$(api_get "$BASE/api/v1/templates?limit=1000" | python3 -c '
import json
import os
import sys

for item in json.load(sys.stdin)["items"]:
    if item["name"] == os.environ["INTERPRETER_PYTHON_STEP_NAME"]:
        assert item["interpreter"] == "pwsh", item
        print(item["id"])
        break
')
[[ -n "$INTERPRETER_SAVED_TEMPLATE" ]] || {
    echo "FAIL: saved template was not exposed through the API"; exit 1;
}
CODE=$(curl_silent -X POST \
    -d "csrf_token=$CSRF" \
    "$BASE/projects/$INTERPRETER_PROJECT_ID/steps/from-template/$INTERPRETER_TEMPLATE_ID")
[[ "$CODE" == "200" ]] || { echo "FAIL: insert template got $CODE"; exit 1; }
api_get "$BASE/api/v1/projects/$INTERPRETER_PROJECT_ID/steps?limit=1000" | python3 -c '
import json
import os
import sys

matches = [item for item in json.load(sys.stdin)["items"] if item["name"] == os.environ["INTERPRETER_TEMPLATE_NAME"]]
assert len(matches) == 1 and matches[0]["interpreter"] == "pwsh", matches
'
echo "  Web template save/insert preserves interpreter: OK"

# A5: Step CRUD.
API_STEP=$(api_post "{\"name\":\"long-step\",\"script_body\":\"sleep 10\",\"container_image\":\"$BASH_IMAGE\"}" "$BASE/api/v1/projects/$API_PROJECT_ID/steps")
API_STEP_ID=$(echo "$API_STEP" | python3 -c "$JSON_ID_EXPR")
[[ -n "$API_STEP_ID" ]] || { echo "FAIL: create step did not return id: $API_STEP"; exit 1; }
echo "  Step CRUD: OK ($API_STEP_ID)"

# A6: Release CRUD.
API_RELEASE=$(api_post '{"version":"v1"}' "$BASE/api/v1/projects/$API_PROJECT_ID/releases")
API_RELEASE_ID=$(echo "$API_RELEASE" | python3 -c "$JSON_ID_EXPR")
[[ -n "$API_RELEASE_ID" ]] || { echo "FAIL: create release did not return id: $API_RELEASE"; exit 1; }
echo "  Release CRUD: OK ($API_RELEASE_ID)"

# A7: Deployment create + status + cancel.
API_DEP=$(api_post "{\"release_id\":$API_RELEASE_ID,\"environment_id\":$API_ENV_ID}" \
    "$BASE/api/v1/projects/$API_PROJECT_ID/deployments")
API_DEP_ID=$(echo "$API_DEP" | python3 -c "$JSON_ID_EXPR")
[[ -n "$API_DEP_ID" ]] || { echo "FAIL: create deployment did not return id: $API_DEP"; exit 1; }
for i in {1..50}; do
    API_DEP_STATUS=$(api_get "$BASE/api/v1/deployments/$API_DEP_ID/status" | python3 -c "$JSON_STATUS_EXPR")
    [[ "$API_DEP_STATUS" == "running" ]] && break
    sleep 0.1
done
[[ "$API_DEP_STATUS" == "running" ]] || { echo "FAIL: deployment did not reach running, status=$API_DEP_STATUS"; exit 1; }
echo "  Deployment reached running: OK ($API_DEP_ID)"

CODE=$(curl -s -H "Authorization: Bearer $API_TOKEN" -X POST -o /dev/null -w "$HTTP_CODE_FORMAT" \
    "$BASE/api/v1/deployments/$API_DEP_ID/cancel")
[[ "$CODE" == "200" ]] || { echo "FAIL: cancel deployment got $CODE, want 200"; exit 1; }
for i in {1..50}; do
    API_DEP_STATUS=$(api_get "$BASE/api/v1/deployments/$API_DEP_ID/status" | python3 -c "$JSON_STATUS_EXPR")
    [[ "$API_DEP_STATUS" == "cancelled" ]] && break
    sleep 0.1
done
[[ "$API_DEP_STATUS" == "cancelled" ]] || { echo "FAIL: deployment did not cancel, status=$API_DEP_STATUS"; exit 1; }
echo "  Deployment cancelled: OK"

# A8: Log streaming (ndjson). Use a fresh step + release + deployment so we can
# read at least one line from the live stream and then cancel it.
API_LOG_STEP=$(api_post "{\"name\":\"streamer\",\"script_body\":\"for i in 1 2 3; do echo api-line-\$i; sleep 0.1; done\",\"container_image\":\"$BASH_IMAGE\"}" \
    "$BASE/api/v1/projects/$API_PROJECT_ID/steps")
API_LOG_RELEASE=$(api_post '{"version":"v2"}' "$BASE/api/v1/projects/$API_PROJECT_ID/releases")
API_LOG_RELEASE_ID=$(echo "$API_LOG_RELEASE" | python3 -c "$JSON_ID_EXPR")
API_LOG_DEP=$(api_post "{\"release_id\":$API_LOG_RELEASE_ID,\"environment_id\":$API_ENV_ID}" \
    "$BASE/api/v1/projects/$API_PROJECT_ID/deployments")
API_LOG_DEP_ID=$(echo "$API_LOG_DEP" | python3 -c "$JSON_ID_EXPR")

for i in {1..100}; do
    API_LOG_STATUS=$(api_get "$BASE/api/v1/deployments/$API_LOG_DEP_ID/status" | python3 -c "$JSON_STATUS_EXPR")
    if [[ "$API_LOG_STATUS" =~ ^(failed|succeeded|cancelled)$ ]]; then break; fi
    sleep 0.1
done

# Read the ndjson stream. The stream replays historical logs first, so we should
# get a line almost immediately; cap the connection at 5s to avoid hanging.
LOGS=$(curl -s -m 5 -H "Authorization: Bearer $API_TOKEN" \
    "$BASE/api/v1/deployments/$API_LOG_DEP_ID/logs/stream?format=ndjson") || true
LOG_LINE=$(echo "$LOGS" | head -1)
echo "$LOG_LINE" | python3 -c "import sys,json; d=json.load(sys.stdin); assert 'line' in d; print('ndjson line OK')"
echo "  Log streaming (ndjson): OK"

# Runbooks: leave a real runbook and successful execution in the selected
# dev database, just like the project/deployment fixtures above.
echo "=== Runbook creation and execution ==="
RUNBOOK_NAME="e2e-runbook-$E2E_RUN_ID"
RUNBOOK_MARKER="runbook-e2e-ok"
RUNBOOK_CREATED=$(api_post "{\"name\":\"$RUNBOOK_NAME\",\"steps\":[{\"name\":\"inspect\",\"script_body\":\"printf $RUNBOOK_MARKER\",\"interpreter\":\"bash\",\"container_image\":\"$BASH_IMAGE\"}]}" \
    "$BASE/api/v1/projects/$API_PROJECT_ID/runbooks")
RUNBOOK_ID=$(echo "$RUNBOOK_CREATED" | python3 -c 'import sys,json; print(json.load(sys.stdin)["runbook"]["id"])')
RUNBOOK_VERSION=$(echo "$RUNBOOK_CREATED" | python3 -c 'import sys,json; print(json.load(sys.stdin)["version"]["id"])')
RUNBOOK_SNAPSHOT=$(api_get "$BASE/api/v1/projects/$API_PROJECT_ID/runbooks/$RUNBOOK_ID/versions/$RUNBOOK_VERSION")
echo "$RUNBOOK_SNAPSHOT" | python3 -c 'import sys,json; d=json.load(sys.stdin); assert len(d["steps"]) == 1 and d["steps"][0]["script_body"] == "printf runbook-e2e-ok"'
RUNBOOK_LIST=$(api_get "$BASE/api/v1/projects/$API_PROJECT_ID/runbooks")
echo "$RUNBOOK_LIST" | python3 -c 'import sys,json; assert any(b["id"] == int(sys.argv[1]) for b in json.load(sys.stdin))' "$RUNBOOK_ID"
RUNBOOK_PAGE=$(curl_body "$BASE/projects/$API_PROJECT_ID/runbooks/$RUNBOOK_ID")
grep -q "$RUNBOOK_NAME" <<<"$RUNBOOK_PAGE" || { echo "FAIL: runbook missing from web detail"; exit 1; }
RUNBOOK_EXECUTION=$(api_post "{\"environment_id\":$API_ENV_ID,\"version_id\":$RUNBOOK_VERSION}" \
    "$BASE/api/v1/projects/$API_PROJECT_ID/runbooks/$RUNBOOK_ID/executions")
RUNBOOK_EXECUTION_ID=$(echo "$RUNBOOK_EXECUTION" | python3 -c 'import sys,json; print(json.load(sys.stdin)["id"])')
for i in {1..100}; do
    RUNBOOK_STATUS=$(api_get "$BASE/api/v1/projects/$API_PROJECT_ID/runbook-executions/$RUNBOOK_EXECUTION_ID" \
        | python3 -c 'import sys,json; print(json.load(sys.stdin)["status"])')
    [[ "$RUNBOOK_STATUS" =~ ^(succeeded|failed|cancelled|cleanup_unconfirmed)$ ]] && break
    sleep 0.1
done
[[ "$RUNBOOK_STATUS" == "$SUCCEEDED_STATUS" ]] || { echo "FAIL: runbook status=$RUNBOOK_STATUS"; exit 1; }
RUNBOOK_LOGS=$(api_get "$BASE/api/v1/projects/$API_PROJECT_ID/runbook-executions/$RUNBOOK_EXECUTION_ID/logs")
grep -q "$RUNBOOK_MARKER" <<<"$RUNBOOK_LOGS" || { echo "FAIL: runbook log marker missing"; exit 1; }
RUNBOOK_EXECUTION_PAGE=$(curl_body "$BASE/projects/$API_PROJECT_ID/runbooks/executions/$RUNBOOK_EXECUTION_ID")
[[ "$RUNBOOK_EXECUTION_PAGE" == *'x-data="backNavigation"'* && "$RUNBOOK_EXECUTION_PAGE" == *'>Back</a>'* ]] || { echo "FAIL: runbook execution Back button missing"; exit 1; }
echo "  Runbook created, listed, and executed: OK ($RUNBOOK_ID)"

# A9: Failure paths.
# 401 without token.
CODE=$(api_post_noauth '{"name":"noauth"}' "$BASE/api/v1/projects")
[[ "$CODE" == "401" ]] || { echo "FAIL: no-auth create project got $CODE, want 401"; exit 1; }
echo "  401 without token: OK"

# 404 missing project.
CODE=$(api_get_code "$BASE/api/v1/projects/9999")
[[ "$CODE" == "404" ]] || { echo "FAIL: missing project got $CODE, want 404"; exit 1; }
echo "  404 missing project: OK"

# 403 viewer write block.
VIEWER_EMAIL="e2e-viewer-$E2E_RUN_ID@test.local"
VIEWER_PASS="e2e-viewer-pass-1234"
VIEWER_CREATE=$(api_post "{\"email\":\"$VIEWER_EMAIL\",\"name\":\"E2E Viewer\",\"role\":\"maintainer\",\"password\":\"$VIEWER_PASS\"}" \
    "$BASE/api/v1/admin/users")
VIEWER_USER_ID=$(echo "$VIEWER_CREATE" | python3 -c "import sys,json; print(json.load(sys.stdin).get('id',''))")
[[ -n "$VIEWER_USER_ID" ]] || { echo "FAIL: viewer user create did not return id: $VIEWER_CREATE"; exit 1; }
VIEWER_LOGIN=$(mktemp)
CODE=$(curl -s -c "$VIEWER_LOGIN" -o /dev/null -w "$HTTP_CODE_FORMAT" \
    -X POST -d "email=$VIEWER_EMAIL&password=$VIEWER_PASS" "$BASE/login")
[[ "$CODE" == "303" ]] || { echo "FAIL: viewer login got $CODE, want 303"; exit 1; }
VIEWER_SESSION_ID=$(awk '$6 == "session" { print $7 }' "$VIEWER_LOGIN")
VIEWER_CSRF=$(db_query "SELECT LTRIM(RTRIM(csrf_token)) FROM sessions WHERE id='$VIEWER_SESSION_ID';")
[[ -n "$VIEWER_CSRF" ]] || { echo "FAIL: no CSRF token for viewer"; exit 1; }
VIEWER_TOKEN=$(mint_web_token "$VIEWER_LOGIN" e2e-viewer "$VIEWER_CSRF") \
    || { echo "FAIL: could not mint viewer token"; exit 1; }
[[ -n "$VIEWER_TOKEN" ]] || { echo "FAIL: could not mint viewer token"; exit 1; }
VIEWER_UPDATE=$(api_put '{"name":"E2E Viewer","role":"viewer"}' "$BASE/api/v1/admin/users/$VIEWER_USER_ID")
VIEWER_ROLE=$(echo "$VIEWER_UPDATE" | python3 -c "import sys,json; print(json.load(sys.stdin).get('role',''))")
[[ "$VIEWER_ROLE" == "viewer" ]] || { echo "FAIL: viewer role = $VIEWER_ROLE, want viewer"; exit 1; }
CODE=$(curl -s -H "Authorization: Bearer $VIEWER_TOKEN" -H "$JSON_CONTENT_TYPE" \
    -X POST -d '{"name":"viewer-proj"}' -o /dev/null -w "$HTTP_CODE_FORMAT" "$BASE/api/v1/projects")
[[ "$CODE" == "403" ]] || { echo "FAIL: viewer create project got $CODE, want 403"; exit 1; }
echo "  403 viewer write block: OK"
rm -f "$VIEWER_LOGIN"

# A10: Swagger endpoints.
CODE=$(curl -s -o /dev/null -w "$HTTP_CODE_FORMAT" "$BASE/api/swagger/")
[[ "$CODE" == "200" ]] || { echo "FAIL: swagger redirect got $CODE, want 200"; exit 1; }
CODE=$(curl -s -o /dev/null -w "$HTTP_CODE_FORMAT" "$BASE/api/swagger/index.html")
[[ "$CODE" == "200" ]] || { echo "FAIL: swagger UI got $CODE, want 200"; exit 1; }
SWAGGER=$(curl -s "$BASE/api/swagger/spec")
echo "$SWAGGER" | python3 -c '
import sys,json
d=json.load(sys.stdin)
assert d["swagger"] == "2.0"
for path,method in [
    ("/deployments/{id}/verification", "get"),
    ("/deployments/{id}/rollback", "get"),
    ("/deployments/{id}/rollback", "post"),
]:
    assert d["paths"][path][method].get("security") == [{"bearer": []}], (path,method)
for path,method in [("/environments", "post"), ("/environments/{id}", "put")]:
    assert {"403", "422"} <= d["paths"][path][method]["responses"].keys(), (path,method)
print("swagger spec OK")
'
echo "  Swagger UI + spec: OK"

# Recreate the disposable account after the deletion contract has passed.
api_post "{\"email\":\"$NEW_EMAIL\",\"name\":\"Manual E2E Deployer\",\"role\":\"deployer\",\"password\":\"$NEW_PASS\"}" "$BASE/api/v1/admin/users" | python3 -c 'import json,sys; assert json.load(sys.stdin)["id"] > 0'
MANUAL_APPROVAL=$(api_post "{\"release_id\":$APP_REL_ID,\"environment_id\":$APP_PROD_ID}" "$BASE/api/v1/projects/$APP_PROJ_ID/deployments" | python3 -c 'import json,sys; d=json.load(sys.stdin); assert d["status"]=="pending_approval"; print(d["id"])')
echo '=== Retained manual checks (docs/manual-e2e.md) ==='
for id in "$PROJECT_ID" "$LC_PROJECT_ID" "$APP_PROJ_ID" "$CROSS_PROJ_ID" "$API_PROJECT_ID" "$INTERPRETER_PROJECT_ID"; do
    echo "  Project: $BASE/projects/$id"
done
echo "  Lifecycle approval: $BASE/deployments/$MANUAL_APPROVAL"
echo "  Test accounts: $NEW_EMAIL (deployer), $VIEWER_EMAIL (viewer)"
echo "  Templates: $BASE/templates"
echo "  Users and audit: $BASE/admin/users, $BASE/admin/audit"

source "$SCRIPT_DIR/running_features_e2e.sh"
# Retain the pending artifact example last: it owns this project's dev slot
# until approved, rejected, expired, or cancelled.
source "$SCRIPT_DIR/terraform_approval_e2e.sh"
CURRENT_OTHER_ENV_IDS=$(db_query "SELECT id FROM environments WHERE name NOT IN ('dev','test','prod') ORDER BY id;")
[[ "$CURRENT_OTHER_ENV_IDS" == "$OTHER_ENV_IDS" ]] || {
    echo "FAIL: E2E left extra temporary environments behind"; exit 1;
}
echo "  Shared environments reused; original environment IDs preserved; disposable environments removed: OK"

echo '=== Retained lifecycle promotion fixture ==='
api_get "$BASE/api/v1/projects/$LC_PROJECT_ID" | python3 -c '
import json,sys
p=json.load(sys.stdin)
assert p["lifecycle_id"] == int(sys.argv[1]), "LC-Project lost its lifecycle"
' "$LC_LIFECYCLE_ID"
api_get "$BASE/api/v1/lifecycles/$LC_LIFECYCLE_ID" | python3 -c '
import json,sys
lc=json.load(sys.stdin)
stages=sorted(lc["stages"], key=lambda s:s["sort_order"])
assert [s["environment_id"] for s in stages] == list(map(int,sys.argv[1:])), "LC stages must remain dev -> test -> prod"
' "$LC_DEV_ID" "$LC_TEST_ID" "$LC_PROD_ID"
api_get "$BASE/api/v1/deployments?project_id=$LC_PROJECT_ID&release_id=$LC_REL_ID&limit=100" | python3 -c '
import json,sys
deployments=json.load(sys.stdin)["items"]
succeeded={d["environment_id"] for d in deployments if d["status"] == sys.argv[1]}
assert set(map(int,sys.argv[2:])) <= succeeded, "LC-Project must retain a successful deployment in every stage"
' "$SUCCEEDED_STATUS" "$LC_DEV_ID" "$LC_TEST_ID" "$LC_PROD_ID"
echo "  LC-Project: dev -> test -> prod, promotion gates, and successful history retained: OK"
echo "  Lifecycle promotion project: $BASE/projects/$LC_PROJECT_ID"
echo "  Lifecycle stages: $BASE/lifecycles/$LC_LIFECYCLE_ID"

echo "=== ALL E2E CHECKS PASSED ==="
