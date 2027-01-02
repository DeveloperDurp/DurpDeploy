# Import project steps and runbooks from Git

Keep the ordered project steps in `.durpdeploy/steps.yaml` at the checkout root.
Select an HTTPS repository and branch for each DurpDeploy project.
Set `folder` to use another path inside the repository.
For [runbooks and schedules](#runbooks-and-schedules), use `runbooks/runbooks.yaml` in that folder.
A repository can contain either manifest or both.
The same project Git source also reads `argocd.yaml` in that folder for managed ArgoCD package workloads (see `docs/argocd.md`).

## Manifest version 1

```yaml
version: 1
steps:
  - name: Backup
    script: scripts/backup.sh
    interpreter: bash
    execution_target: local
    container_image: harbor.durp.info/dockerhub/library/bash:5.2
    timeout_seconds: 120
    max_retries: 1
    network_mode: none
    variable_names: [BACKUP_BUCKET]
  - name: Deploy
    script: scripts/deploy.py
    interpreter: python3
    execution_target: agent
    agent_selectors: [production]
```

Use each step name once. Names are case-sensitive.
List the steps in execution order.
Use `script` for the path to a Bash, PowerShell, or Python file.
Use the `StepRequest` model at `/api/swagger/` for the execution fields.
Use `interpreter: bash`, `pwsh`, or `python3` for script steps.
Set `execution_target: agent` and `agent_selectors` for remote execution.
For container execution, set `container_image` to an image with the selected interpreter.
Omit `sort_order` and `script_body`.

For `kind: ansible`, set `ansible.playbook` and `ansible.inventory` to file paths.
For SSH connections, set `ansible.known_hosts` to a file path.
Keep the other Ansible fields under `ansible` as in the public step API.
Keep variable values and SSH private keys in DurpDeploy.

To bundle a multi-file Ansible project directly from Git, set `ansible.project_dir` to a repository-root relative directory.
When `ansible.project_dir` is set, DurpDeploy resolves `ansible.playbook` inside `ansible.project_dir`.
Keep `ansible.inventory` and `ansible.known_hosts` relative to the selected manifest folder.
Do not overlap `ansible.project_dir` with an ArgoCD `workload_path`.
Do not set inline `ansible.files` or `ansible.playbook_path` in `steps.yaml`.

```yaml
version: 1
steps:
  - name: Deploy Service
    kind: ansible
    execution_target: local
    container_image: registry.example/ansible@sha256:REPLACE_WITH_DIGEST
    network_mode: bridge
    ansible:
      connection: ssh
      project_dir: ansible
      playbook: site.yml
      inventory: inventory.yml
      ssh_key_variable: SSH_KEY
      known_hosts: known_hosts
```

Resolve non-bundle references from the selected folder.
Use forward slashes and omit absolute paths and `.` or `..` components.
DurpDeploy reads regular Git blobs and rejects links, submodules, NUL bytes, and invalid UTF-8.
The manifest rejects unknown fields.
Each manifest permits 64 steps and 128 distinct single-file references.
The limit for each manifest file is 256 KiB.
Non-bundle content permits 256 KiB per file and 8 MiB per manifest.

Each Ansible project permits 256 supporting files and 500 files and directories in total.
Each file permits 256 KiB of UTF-8 text.
The bundle limit is 2 MiB per step, including the playbook.
Each manifest permits 16 MiB (16,777,216 bytes) across all bundles.
Count each reference to a shared project separately.
These limits apply separately to `steps.yaml` and `runbooks/runbooks.yaml`.

## Ownership and release snapshots

The manifest describes the entire desired project step list.
Include existing steps that you want to keep.
A matching name keeps its step ID. A rename appears as a removal and an addition.
If an existing name matches multiple steps, resolve the duplicate names before importing.
The preview lists added, modified, removed, and reordered steps.
When you import a preview directly, confirm any replacement or removal.
Web edits remain available. The source status reports drift when project steps differ from the applied Git commit.
The next preview shows a unified diff of how Git would change each step.

### Create a release from Git

For projects with Git steps and no Git ArgoCD workloads, **Create Release** checks the configured branch immediately.
The API performs the same check when you send only `version`.
The server updates project steps and saves the same steps, scripts, and Ansible files in the release.
If release creation fails, the project keeps its previous steps.
The release records the repository URL and commit SHA unless you supply different source details.

If the update removes steps or replaces manual edits, review the pending revision on **New Release**.
If the commit has not changed, release creation still stages a preview of the manual edits.
If the first import changes the existing step order, approve the preview before creating the release.
If the Git source changes during release creation, review the new source and retry.
Select the approval and confirmation boxes as applicable.
If Git cannot supply valid steps, correct the problem before you retry.
A release does not approve runbooks or schedules.
If the last check found only runbooks, release creation uses local deployment steps without contacting Git.
On upgrade, the server rechecks failed Git previews that could contain unvalidated deployment steps.
If Git is unavailable, restore access before you retry these releases.
The upgrade keeps approved runbooks and saved releases.
For Git ArgoCD workloads, use the [approval procedure](argocd.md#connect-and-approve-a-git-revision).

To select a reviewed preview through the API, pass `git_preview_token` when you create the release.
If the preview requires confirmation, set `confirm_git_replacement` to `true`.
To use an earlier import without another branch check, pass its `steps_revision`.
A competing edit or import that changes the captured steps causes a conflict.
Use the existing release provenance fields for the Git URL, full SHA, and CI run URL.
DurpDeploy records caller-supplied provenance.
The steps revision checks the captured content. It does not verify Git provenance.
Existing releases and deployments retain their snapshots after an import.
Release refresh still captures the current project steps and keeps its existing provenance rules.

## Set up Git in Edit Project

Open **More ▾ → Edit Project** in the project sub-navigation.
Expand **Git**.
If you are a Project Administrator, enter the repository URL, branch, and optional manifest folder.
For a private repository, expand **HTTPS credentials**.
Enter a Git username and a password or read-only access token.
Select **Save Git Source**.
Select **Check Git Now** to schedule an immediate check, or wait for the next periodic check.
Select **Refresh Git Status** to load the latest check results.
Review the pending commit, the listed changes, and each step diff.
If the preview lists replacements or removals, select the confirmation checkbox after review.
Select **Approve Git Revision** to apply the staged steps.
If you are a Project Administrator, open **Export** to download a ZIP or push the current steps to a new Git branch.
When pushing directly to Git, you can enable automatic merge request creation and supply optional one-time write credentials.

## Export an initial commit

Use a Project Administrator token to download the current project steps.
Extract the archive at the root of your Git checkout.
Review the files before you commit them.

```bash
api="$DURPDEPLOY_URL/api/v1/projects/$DURPDEPLOY_PROJECT_ID/steps"
curl --fail -H "Authorization: Bearer $DURPDEPLOY_TOKEN" \
  "$api/git-export" -o durpdeploy-steps.zip
unzip durpdeploy-steps.zip
git add .durpdeploy/
git commit -m "Seed deployment steps"
```

The archive contains `.durpdeploy/steps.yaml`, scripts, and Ansible files.
Variable and credential references remain in the manifest. Their values stay in DurpDeploy.
Remove any secrets that are already literal text in your scripts or Ansible files before committing.
If the export returns `409`, correct the reported step validation or manifest limit.
Push the initial commit to the branch that DurpDeploy will poll.

## Push steps directly to a new Git branch

If a Git source is configured, a Project Administrator can push current steps to a new branch without downloading a ZIP.
DurpDeploy commits the manifest and script files under the configured manifest folder off the configured base branch.
For a manifest folder other than `.`, the step export replaces tracked files inside that folder on the new branch.
It preserves the `runbooks/` directory and files outside the folder.
A step export without ArgoCD also preserves `argocd.yaml`.
It never overwrites or force-pushes an existing branch.

```bash
api="$DURPDEPLOY_URL/api/v1/projects/$DURPDEPLOY_PROJECT_ID/steps"
curl --fail -H "Authorization: Bearer $DURPDEPLOY_TOKEN" \
  -H 'Content-Type: application/json' -X POST \
  -d '{"branch":"durpdeploy/export-steps","create_merge_request":true}' \
  "$api/git-export/push"
```

Leave `username` and `password` empty to reuse saved Git source credentials.
Any Project Administrator can push using saved credentials when those credentials have write access.
To keep saved polling credentials read-only, supply one-time `username` and `password` fields in the push request.
DurpDeploy does not store one-time push credentials.
When `create_merge_request` is `true` and the Git server advertises `push-options` (such as GitLab), DurpDeploy sends `merge_request.create`, `merge_request.target`, and `merge_request.title` push options and returns any same-origin `merge_request_url`.
If the remote server does not advertise `push-options`, DurpDeploy still pushes the new branch and reports `merge_request_status: "unsupported"`.

## Link a branch and approve a revision

The DurpDeploy image includes Git for periodic checks.
For a standalone server, install up-to-date Git and Bash executables on its path.
If the standalone server runs in a container, use an init process that reaps orphaned Git helpers.
Use a repository that supports smart Git over HTTPS.
Use a repository URL without credentials, query parameters, or fragments.
For a private repository, send `username` and `password` with the source request.
Use the access token as the password if your Git server supports it.
Omit both fields to keep saved credentials for the same repository URL.
If the repository URL changes, send new credentials or set `remove_credential` to `true`.
To remove credentials from a source, set `remove_credential` to `true` and omit the credential fields.
DurpDeploy encrypts the username and password. The source status reports `has_credential`.
Trust the Git server certificate on the DurpDeploy server.
Use a Project Administrator token to configure the source.
Use a Project Maintainer token to approve a preview.

Set the API base to your project's Git step routes.

```bash
api="$DURPDEPLOY_URL/api/v1/projects/$DURPDEPLOY_PROJECT_ID/steps"
auth="Authorization: Bearer $DURPDEPLOY_TOKEN"
curl --fail -H "$auth" -H 'Content-Type: application/json' -X PUT \
  -d '{"repository_url":"https://git.example.org/team/deploy.git","branch":"approved"}' \
  "$api/git-source"
```

DurpDeploy checks a new source on the next worker tick.
It checks again about once a minute.
Send `POST /projects/{id}/steps/git-check` with a Project Maintainer token to schedule an immediate check.
A check reads the branch tip and stages its files when the commit changes.
It reports errors in the source status.
A check that cannot read the remote keeps any staged preview and reports the error.
An invalid commit on the branch clears the pending preview and keeps the applied steps.

```bash
curl --fail -H "$auth" -X POST "$api/git-check"
curl --fail -H "$auth" "$api/git-source"
curl --fail -H "$auth" "$api/git-preview"
```

Review the commit SHA, the proposed changes, and each step diff.
The preview reports names, step IDs, actions, one-based positions, and unified YAML diffs.
For bundled Ansible steps, each change also includes `ansible_bundle` with file count, byte size, and per-file diffs.
Bundle diffs redact private key blocks and omit raw file diffs for non-author readers.
Pass its `preview_token` to approve and apply that revision.

```bash
curl --fail -H "$auth" -H 'Content-Type: application/json' \
  -d '{"preview_token":"TOKEN_FROM_PREVIEW","confirm_replacement":true}' \
  "$api/git-import"
```

Set `confirm_replacement` after you review modifications and removals.
If the API returns `409`, read the current preview again.
The approval uses the staged commit and checks the current project steps.
It does not fetch the remote branch during approval.
The approval response includes `steps_revision`, `repository_url`, and `commit_sha`.
Pass those fields to release creation with the new release version.
DurpDeploy tracks approved and pending commits separately for project steps and runbooks.
A new commit with identical steps can be approved without creating duplicate steps.

Use `DELETE /projects/{id}/steps/git-source` to disconnect the branch.
DurpDeploy keeps the project steps, releases, and deployments.
To recover a prior revision, select a branch that points to it and approve the preview.

## Runbooks and schedules

Use the [project Git source](#set-up-git-in-edit-project) for runbooks.
A project with only runbooks does not need `steps.yaml`.
Keep secrets and variable values in DurpDeploy.
Review scripts and Ansible files for embedded credentials before you export or commit them.

Save this manifest as `.durpdeploy/runbooks/runbooks.yaml`.

```yaml
version: 1
runbooks:
  - name: Check disk space
    description: Show free space in the execution container
    steps:
      - name: Report usage
        interpreter: bash
        script: disk/check.sh
        container_image: harbor.durp.info/dockerhub/library/bash:5.2
    schedules:
      - name: Nightly
        environment: Staging
        cron: "0 2 * * *"
        enabled: false
        version: latest
```

Save this script as `.durpdeploy/runbooks/disk/check.sh`.

```bash
df -h /
```

Use the [step fields and file limits](#manifest-version-1) above.
Resolve scripts and individual Ansible files relative to `runbooks.yaml`.
Keep `ansible.project_dir` relative to the repository root.
The 64-step limit applies across the runbook manifest.
Each runbook needs at least one step.
Runbooks cannot create artifact approval gates.

If the project requires a package, set `artifact_release_id` to a deployment release ID from the same project.
To reuse an existing runbook pin, set `keep_artifact_pin: true` instead.

Use a unique runbook name in the project.
Use a stable schedule name within each runbook.
Select an existing environment by name from the project’s available environments.
Use five cron fields in server local time.
Set `enabled: true` to enable the schedule after approval.
An omitted `enabled` defaults to `false`.

Use `latest` to follow the latest saved version.
To pin a schedule, use an existing runbook version number, such as `version: 2`.
The manifest uses the version number shown in the UI.
The local schedule API uses the database version ID.

### Move existing runbooks to Git

1. As a Project Administrator, open **Edit Project** → **Git** → **Export**.
2. Select **Export runbooks ZIP**.
3. Extract the archive at the checkout root.
4. Review the definitions, files, and schedules.
5. Keep the generated schedule names to preserve existing schedule identities.
6. Omit runbooks that should stay local from the initial manifest.
7. Commit the files to a branch for review.
8. Merge the reviewed files into the branch that DurpDeploy checks.

For direct export, select **Push runbooks to Git** instead of downloading the ZIP.
Use a new branch and the [step export credential options](#push-steps-directly-to-a-new-git-branch).
The push preserves unrelated files and replaces the contents of generated Ansible project directories.
The export contains current definitions and schedule settings.
Execution history, prior versions, local pauses, and package files stay in DurpDeploy.

### Approve and recover runbooks

As a Project Maintainer or Administrator, select **Check Git Now**.
Select **Refresh Git Status**.
Under **Runbooks and schedules**, review the commit SHA and expand each change.
Confirm each requested ownership transfer or deletion after review.
Select **Approve runbook revision**.

One approval applies all staged runbooks and schedules together.
Deployment steps and ArgoCD have a separate approval.
Approval does not start an execution.
A script or step change creates a version with the repository URL and commit SHA.
A schedule change alone preserves the current version.

Adoption preserves the matching local runbook ID, versions, and history.
After adoption, edit the definition and schedules in Git.
Other local runbooks remain editable.
Disconnecting the Git source stops polling and leaves managed definitions read-only.

To stop future runs, open the runbook and select **Pause**.
The local pause survives restarts and imports for that schedule name.
A paused Git schedule blocks deletion of its environment, even after removal from the manifest.
Before deleting the environment, retarget the schedule in Git and approve the change.
If necessary, restore the schedule with the same name and a different environment.
Renaming a schedule creates a separate schedule.
To recover, revert the change in Git and approve the corrected revision.
If Git enables the schedule, select **Resume** to clear the local pause.

Omitting a managed runbook from a valid manifest proposes deletion.
A rename proposes a deletion and an addition.
An explicit `runbooks: []` proposes deletion of all managed runbooks.
A missing or unreadable manifest cannot authorize deletion.
Unfinished executions or unconfirmed cleanup block deletion and the entire import.
Confirmed deletion disables schedules and retains history.
Deleted names remain reserved, even after a Git revert.

### Public API for Git runbooks

Use `/api/v1/projects/{id}/runbooks` to automate Git runbook sync and export:

| Method | Suffix | Purpose |
| --- | --- | --- |
| GET | `/git-preview` | Read the staged Git runbook and schedule diff, commit SHA, and preview token |
| POST | `/git-import` | Approve and apply the reviewed Git runbook revision using the preview token |
| GET | `/git-export` | Download a ZIP archive of current runbook definitions and schedules |
| POST | `/git-export/push` | Push exported runbook definitions and schedules to a new Git branch |

## Create a release from GitLab CI

Approve the preview in DurpDeploy before you run the release job.
Set `DURPDEPLOY_APPROVED_SHA` and `DURPDEPLOY_STEPS_REVISION` from the approval response.
Set `DURPDEPLOY_URL` and `DURPDEPLOY_PROJECT_ID` for the target project.
Store `DURPDEPLOY_API_TOKEN` as a masked variable with permission to create releases.
Use a job image with `curl` and `jq`.

```yaml
record_git_steps_release:
  stage: deploy
  when: manual
  script:
    - |
      test "$CI_COMMIT_SHA" = "${DURPDEPLOY_APPROVED_SHA:?Set the approved commit SHA}"
      payload=$(jq -n \
        --arg version "$CI_COMMIT_SHA" \
        --arg repository_url "$CI_PROJECT_URL" \
        --arg commit_sha "$CI_COMMIT_SHA" \
        --arg ci_run_url "$CI_PIPELINE_URL" \
        --arg steps_revision "${DURPDEPLOY_STEPS_REVISION:?Set the approved steps revision}" \
        '{version: $version, repository_url: $repository_url, commit_sha: $commit_sha,
          ci_run_url: $ci_run_url, steps_revision: $steps_revision}')
      curl --fail-with-body --silent --show-error \
        --header "Authorization: Bearer $DURPDEPLOY_API_TOKEN" \
        --header "Content-Type: application/json" \
        --header "Idempotency-Key: gitlab-release-$CI_PIPELINE_ID" \
        --data-binary "$payload" \
        "$DURPDEPLOY_URL/api/v1/projects/$DURPDEPLOY_PROJECT_ID/releases"
```

If the job returns `409`, review the current project steps before you retry.
Retry with the same payload and idempotency key.

## Transfer limits

Each check resolves the exact selected branch and reads at most 32 MiB of Git traffic.
DurpDeploy uses a temporary bare repository and discards it after the check.
It reads the manifest and supporting files from the resolved commit.
The Git process uses an internal relay with a temporary access key.
The relay sends saved or one-time credentials to the configured HTTPS repository.
