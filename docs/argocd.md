# ArgoCD application deployment

Deploy workload YAML or Helm charts from ZIP packages or Git repositories, or connect an existing ArgoCD Application.
ArgoCD performs synchronization in both modes.
One DurpDeploy project can configure an ArgoCD target for each environment.
Each target chooses an Application and its workload destination.
The project shares its package repository and releases across environments.

## Register an ArgoCD instance

1. Open **Admin → ArgoCD instances** as a global administrator.
2. Expand **Register an instance** if the form is closed.
3. Enter the instance name, HTTPS URL, and scoped ArgoCD API token.
4. Select **Register instance**.
5. Open the DurpDeploy project's ArgoCD configuration.
6. Choose an ArgoCD instance and enter the Application and workload destination.
7. Save the configuration to authorize and bind the target for that environment.

DurpDeploy reads the HTTPS certificate during registration.
Select **Trust invalid cert** to enroll the current certificate even if standard verification fails.
DurpDeploy checks that exact certificate before it sends the ArgoCD token.
Use an endpoint you control when you first register the instance.
When the certificate changes, register the replacement and update target grants.
The API also accepts a custom CA certificate.

Reuse the same instance when its token can serve multiple targets.
Open **Advanced** to use an Application namespace other than `argocd`.
Select a cluster name from the connected ArgoCD instance.
Give the instance token `clusters, get` permission for that cluster.
DurpDeploy saves the resolved cluster endpoint with the grant.
Use the exact workload namespace in the grant.
For package deployment, enter the planned Application name before the first deployment.

Rotate a token in **Admin → ArgoCD instances**.
Linked targets use the replacement token with the same Application and destination.
To change the endpoint or CA, register an instance with the new settings.
Open each target and authorize its Application on the replacement instance.
To retire an instance, unlink its targets from their projects.
Delete the instance to remove its token and unused grants.
Use **Unlink Application** on either project target form.
Deleting an unlinked environment also removes its unused grants.

On upgrade, DurpDeploy groups targets that share the same saved endpoint and CA.
Each imported target keeps its original credential and grant.
The upgrade preserves deployment history and private Helm source URLs.
Targets that existing API clients later create with their own credentials keep that configuration across restarts.
Back up the database and matching encryption key before upgrading.
To roll back a database with instance bindings, restore the pre-upgrade backup and key.

## Set up promotion

1. Create a lifecycle with the `dev`, `tst`, and `prod` environments in that order.
2. Set the approvals for each stage.
3. Assign the lifecycle to the project.
4. Open **More ▾ → ArgoCD** in the project sub-navigation.
5. Configure the destination for each stage.
6. Use **Manage targets** to add the remaining stages.

Stages on different clusters can share the same workload namespace.
If two stages target the same cluster, use different workload namespace names.
On one ArgoCD instance, an in-cluster destination can share a workload namespace with a distinct remote cluster.
When two stages use separate ArgoCD instances, each instance can target its own in-cluster address in the same namespace.

Create the package release once.
On the release page, select **Deploy release** and choose `dev`.
After a successful deployment, open the same release and select `tst`.
After a successful `tst` deployment, select `prod` and request its approval.
Each package stage requires a successful ArgoCD deployment of the same package generation in the previous stage.
Refreshing the package snapshot requires a new successful deployment through the preceding stages.
Each existing-source stage reads its own Application's resolved source revisions for review.

The environment is fixed for a saved target.
Select another environment to configure a separate target.
An upgrade preserves each existing target, its private chart URL, and its recorded deployments.
Rolling back the target migration requires at most one target and source per project.
Back up the database and matching encryption key before upgrades or rollback.

## Deploy workload YAML from packages

1. Open **More ▾ → ArgoCD** in the project sub-navigation.
2. Select **Set up new Application**.
3. If neither a Git source nor a ZIP package repository is configured, use the inline alert to **Configure Git source** or **Set up ZIP package repository** (then select **Save and continue ArgoCD setup**).
4. Enter the package directory inside the ZIP.
5. Select the DurpDeploy environment.
6. As a global administrator, fill in the target fields. As a maintainer, choose an approved target.
7. Select **Save Application**.
8. If the package version is new, create its release on the **Releases** page.
9. On the project page, select **Deploy…** (or **Deploy to `<environment>`** when promoting).
10. Select the release and environment.
11. Select **Review deployment**.
12. Review the destination and resources.
13. Select **Deploy** or **Request Approval**.
14. If approval is required, approve the deployment through the existing workflow.
15. Open the deployment to read synchronization and verification results.

To deploy another version, select **New Release** on the **Releases** page.
Enter the package version.
Select **Create package release**.
Open the new release and select **Deploy release**.
The release form shows invalid or duplicate versions for correction.
If preparation offers validated workload folders, select a folder.
Select **Save folder and prepare**.
To enter a different path, select **Enter folder manually**.
The page prepares the selected release for review.

Saving settings and preparing a package cause no ArgoCD writes.
Preparation freezes the exact package generation and encrypted chart bytes.
DurpDeploy creates the Application on the first deployment.
If the AppProject is missing, the deployment review shows the AppProject to create.
AppProject creation requires administrator approval for the deployment.
After approval, DurpDeploy creates it before registering the Helm source.
For an AppProject DurpDeploy created for this project, review any policy additions in the deployment plan.
An administrator approves the additions through the deployment approval workflow.
DurpDeploy adds the target permissions before it registers the Helm source.
Later deployments reuse the same managed Application and update its configuration as needed.
An Application name collision blocks deployment.
DurpDeploy does not adopt unrelated Applications.
Automatic synchronization and pruning remain disabled.
Resources removed from a later package remain in the namespace.
ArgoCD can report OutOfSync while those resources remain.

Include rendered `.yaml` or `.yml` files below the selected directory, or select a Helm chart directory.
Use `.` to select the ZIP root.
Multi-document YAML is supported.
The limit is 2 MiB and 500 resources.

DurpDeploy accepts all Kubernetes resource types in plain YAML and rendered Helm packages, including Git snapshots.
Examples include Traefik Middleware, custom resource definitions, and cluster roles.
ArgoCD and the destination cluster determine which API versions and kinds are available.
DurpDeploy validates and counts each resource in a Kubernetes list separately.
A successful preview does not guarantee that the cluster can apply each resource.

New managed AppProjects allow all namespaced and cluster-scoped resource types with `*/*` rules.
A global administrator must approve creation or expansion of these grants.
Check `app_project_resource_kinds` in the deployment plan.
DurpDeploy does not update external AppProjects.

**Warning** — Cluster-scoped resources can change access and affect workloads outside the destination namespace.
All Applications in the AppProject share these permissions.
Use trusted package sources and authors.
Limit the destination credential to the permissions that the workloads need.
Omit `metadata.namespace` for cluster-scoped resources.
ArgoCD supplies the destination namespace for namespaced resources that omit it.
The inventory namespace identifies the deployment destination and does not establish resource scope.

Omit `metadata.namespace`, or set it to the configured destination namespace.
Remove server-generated metadata and status.
Aliases, duplicate keys, duplicate resource identities, hooks, and `argocd.argoproj.io/*` or `helm.sh/*` annotations are rejected.
Pruning remains disabled on managed Applications.
Kustomize input is unsupported.
Package scripts do not run.
The inventory hides Secret bodies and configuration values.

### Use DurpDeploy variables in a Helm chart

Put `Chart.yaml`, `values.yaml`, and the `templates/` directory in the ZIP.
Set **Package directory** to the folder that contains `Chart.yaml`.
Define non-secret variables in the project or lifecycle.
Use an environment scope for values that differ across targets.
Reference the variables in the chart's top-level `values.yaml`.

```yaml
replicaCount: ${REPLICAS}
image:
  tag: "${IMAGE_TAG}"
```

DurpDeploy resolves `${NAME}` in YAML values and leaves mapping keys unchanged.
A quoted reference or a reference in a larger string produces a string.
A whole, unquoted reference can supply a JSON number, boolean, or null.
Preparation reports any missing or secret variable referenced by the chart.
Use plain workload YAML for packages with no template rendering.

#### Use a Helm value path as the variable name

Open **Project Variables**.
Add or edit a non-secret variable.
Enter `image.tag` in **Name**.
Enter the replacement in **Value**.
Save the variable.

Use one YAML mapping document in `values.yaml`.
Point the path to an existing scalar defined directly in the file.
Use dots for nested fields and zero-based indexes for lists, such as `containers[0].image`.
Prefix a top-level key with a dot, such as `.replicaCount`.
Escape a literal dot in a key with `\.`.
Choose a variable whose value matches the chart's field type.
Use `true` or `false` for boolean values.
Use the same variable name in each environment override for that path.
If the mapped field has a placeholder, the path mapping takes precedence.
DurpDeploy snapshots paths with project variables in the release.
Previously reviewed workloads stay frozen.

Create the release after setting its project variables, or refresh the release to capture changes.
Select **Deploy** and choose the release and environment.
DurpDeploy applies environment-scoped overrides to the release and inherited lifecycle variables.
It renders the chart locally and freezes the validated workloads for review.
The same release can render different workloads for each environment.
DurpDeploy assigns a stable Helm release name to each ArgoCD target.

Include any chart dependencies in the ZIP.
The renderer uses Helm's client-side template mode and skips values schema validation.
The DurpDeploy container image includes Helm and Bash.
For a native Linux server, make Helm and Bash available in the server's `PATH`.

### Private source

DurpDeploy wraps the validated workloads in a minimal Helm chart.
It emits the bundled file literally without evaluating its contents as templates.
ArgoCD reads the private immutable source from this DurpDeploy server.
Each environment has its own private source and read credential.
Each source retains up to 1,000 distinct published versions.
Published revisions are not evicted automatically.

### Platform setup

Set `DURPDEPLOY_URL` to the stable HTTPS origin before configuring Applications.
ArgoCD must reach that URL and trust its certificate.
For an existing AppProject, permit the exact destination.
ArgoCD includes the registered project-scoped Helm source in its effective policy.
An explicit source deny rule still blocks deployment.
Read the source URL under **Platform handoff and requirements** after saving settings.
ArgoCD creates a missing workload namespace during package sync when the AppProject permits setup.
The normal deployment approval rules apply.
Give the destination cluster credential permission to read and create the namespace.
Grant the ArgoCD token `clusters, get` for the destination cluster.

For automatic setup, give the token `projects, get` and `projects, create` for the AppProject name.
DurpDeploy uses the reviewed chart source and destination for a new AppProject.
With ArgoCD 3.3 or later, DurpDeploy tracks automatic namespace creation with an exact Namespace entry.
For earlier ArgoCD versions, use a pre-created workload namespace.
If the cluster registration disables cluster resource management, use a pre-created workload namespace.
Choose a workload namespace outside the ArgoCD installation namespace.
Use one shared AppProject for environments on the same ArgoCD instance.
Add each environment's exact destination server, workload namespace, and private chart source to the shared policy.
DurpDeploy can add destinations, sources, and missing allowlist entries to an AppProject it created for this project.
Cluster capability upgrades keep the current Namespace creation policy for existing destinations.
Give the token `projects, update` on the AppProject.
Give the token `repositories, update` on the raw chart source URL.
The policy check uses the raw URL, without the AppProject prefix.
Give the token `clusters, update` on any new destination server.
If cluster resource rules change, grant `clusters, update` on all servers in the resulting policy.
Some ArgoCD versions cannot verify `clusters, update` for a raw cluster URL without a write.
Deployment review identifies this limitation.
All Applications in the AppProject share its policy.
An applied policy update stays in place after deployment cancellation.
The token can verify Application absence only in projects it can read.
For an AppProject with no matching DurpDeploy creation record, configure the policy in ArgoCD.
To let ArgoCD create those namespaces, list each Namespace by name in the cluster resource allowlist.
Set `durpdeploy.io/create-workload-namespace` to `"shared"` on the AppProject.
Use literal source URLs and server addresses in that policy.
Leave the cluster resource denylist empty or deny `kube-*` Namespaces by name.
For inherited or project-scoped cluster access, leave the annotation unset and use a pre-created namespace.
Limit managed Application edits in ArgoCD to the DurpDeploy credential and trusted platform administrators.
For a single-target AppProject, the annotation value `"true"` continues to enable namespace creation.
Prepare a new deployment if the shared AppProject policy changes after review.

Grant `applications` permissions `get`, `create`, `update`, and `sync` for the intended Application.
Grant `repositories, get` and `repositories, create` on `APP_PROJECT/HELM_URL`.
Use scoped credentials instead of an administrator token.
DurpDeploy registers a generated read credential restricted to this project source.
That credential grants no application write authority.

DurpDeploy verifies token authentication before it accepts registration or rotation.
Deployment review asks ArgoCD to check the scoped permissions for the planned operations.
DurpDeploy checks the prerequisites again before it sends the first write.
If a permission check fails, the error identifies the resource, verb, and object.
Review warns when ArgoCD cannot verify a prerequisite.
For a preconfigured external AppProject, `projects, get` is optional.
Without it, ArgoCD validates the AppProject policy during deployment.
Grant `projects, get` for AppProject creation, policy updates, and verification of a policy frozen in the plan.

For an existing registered repository, ArgoCD checks the Helm index with its stored credentials.
For a new repository, ArgoCD checks the index after it registers the approved source.
DurpDeploy checks readable AppProject source policy again before it changes the Application.
The review never publishes a chart.
Check repo-server reachability and TLS trust when the Helm index check fails.
Cluster registration shows the allowed namespaces.
It cannot verify Kubernetes permissions or confirm that a pre-created namespace exists.

### Approval and recovery

An approval binds the package bytes, destination, settings, and managed Application identity.
Changed settings or release refresh invalidate unsubmitted plans.
If you delete a package-managed Application in ArgoCD, prepare a new deployment for the same target.
When ArgoCD confirms the Application is missing, the review shows that DurpDeploy will create it.
DurpDeploy binds the new Application to the target after ArgoCD confirms creation.
If a cancelled deployment created the Application, review the same package again to complete the deployment.
Accepted deployments retain their frozen package bytes.
Credential-only rotation preserves accepted targets.
An external UID, ownership, source, destination, or automation change blocks an unsafe deployment.
Review the proposed destination change before approving an update.
Resources in the previous namespace remain because pruning is disabled.

DurpDeploy records intent before registering a source, configuring an Application, or requesting synchronization.
After an uncertain write, it reads ArgoCD state without repeating that write.
The queue remains blocked until the result can be confirmed.
Cancellation prevents later writes where possible and waits for accepted work to settle.
Cancellation does not undo accepted configuration or workload changes.

Unlinking retains published source bytes and read access.
Published sources and deployment history prevent deletion of required project or release records.
Back up the database and matching key before migration or key rotation.
Finish deployments that create or use shared AppProjects before downgrading.
Downgrading invalidates deployment plans that would create an AppProject.
If an older worker rejects a shared AppProject deployment during an upgrade, prepare it again after the upgrade.
Key rotation covers Application credentials, source credentials, and encrypted chart revisions.
The down migration refuses retained operations or published sources.
Recover workload configuration through a new approved deployment of an earlier package version.
Restore application data through its separate backup process when required.

## Connect an existing Application

Existing-source mode reads the destination from the Application.
It does not create the Application or change its source.

1. Open the project.
2. Open **More ▾ → ArgoCD**, then select **Connect existing Application**.
3. Select the DurpDeploy environment for this destination.
4. As a global administrator, fill in the target fields. As a maintainer, choose an approved target.
5. Select **Connect Application**.
6. Confirm the destination namespace on the project and ArgoCD pages.

Read the complete selected environment below the connection selector.

The Application resource namespace usually contains ArgoCD.
The destination namespace contains the deployed application resources.
These namespaces can differ.
The ArgoCD project (AppProject) groups Applications and restricts their allowed source repositories and destinations.
It is separate from the DurpDeploy project.

If the environment does not exist, select **Create environment**.
Save the environment to return to the connection with that environment selected.
If the instance is missing, ask a global administrator to register it.
If an approved target is missing for a maintainer, ask a global administrator to configure the target.
If certificate verification fails, ask the administrator to check the instance certificate and server name.

Each connection binds its fixed Application destination to one DurpDeploy environment in the project.
Every sync must use that environment.
Deployers cannot select another environment to bypass promotion or approval.
Maintainers configure this binding.
An unsettled operation blocks binding changes.
Changing the endpoint, Application identity, destination, or environment permanently invalidates unsubmitted requests.
Unlinking also invalidates those requests.
Returning to the previous configuration does not restore them.
Credential changes preserve requests when the endpoint, Application, environment, and trust settings stay the same.
Selecting a different grant invalidates unsubmitted requests.
After changing a package target's destination, live workload details resume when the Application matches the new grant.

Grant ArgoCD `applications, get` and `applications, sync` permission for the selected Application.
Some ArgoCD policies also require `override` permission for pinned source revisions.
Limit the ArgoCD project's allowed destinations to the intended cluster and namespace.
Do not use an administrator token for normal operation.

DurpDeploy encrypts catalog credentials and accepted connection snapshots.
Server key rotation includes both stores.
Connection updates require the current connection revision.

## Read status

Open the project's **ArgoCD** page.
During an active request, the page updates automatically every five seconds.
Check **Current deployment** for the in-progress release and its result.
Select **View deployment** to open progress or approval details.
After completion, check **Latest deployment** for the final result.
Select **View deployment** to open the record.
Select **Refresh status** to read the latest observations available from ArgoCD.
The page confirms when the refresh finishes.

Read the **Application health** and **ArgoCD sync** badges separately.
The badges show **Up to date**, **Changes pending**, **Starting**, or another reported state.
The Application components section shows resources in the linked destination namespace.
The overview shows up to 500 managed resources.
DurpDeploy shows child resources below their owners when ArgoCD reports the ownership links.
For example, a Deployment can show ReplicaSets and their Pods.
Select **Child resources** to collapse or expand a branch.
Select a ReplicaSet to hide or show its Pods.
Pod rows show health, status, and container readiness when available.

If the resource tree is unavailable, the overview still shows managed resources.
Select **Refresh status** to try again.
**Not reported** means no current health assessment is available.
The API retains the original ArgoCD status values.

Read **ArgoCD checked** for the time ArgoCD compared the Application with its source.
Expand **Source revision** below the components to see the complete identifier.
Deployment history shows release labels and environment names.
On a phone, component and deployment cards show status beside each item.
Select **View components** beside Application health to open the component list.

If a resource stays unhealthy, ask your platform team to inspect its events in ArgoCD.
Include the resource name and destination namespace.

An Application can be synchronized while its workloads are progressing.
A deployment succeeds only after ArgoCD reports Healthy status for the approved revision.
OutOfSync status blocks success unless only resources that require pruning remain OutOfSync.
Unavailable or stale observations show unknown synchronization and health.
Observations become stale after five minutes.
Connection reads do not synchronize workloads.

### Inspect application components

Select an environment on the ArgoCD project page.
Select a resource name under **Application components**.
Workload details include replica counts, container images and ports, conditions, and owned resources when available.
Pod visibility follows the AppProject policy for Pods and ReplicaSets.
Service details include addresses and ports.
Ingress details include route hosts and backends.
PersistentVolumeClaim details include storage and binding status.
ConfigMap and Secret details show key names only.
Custom resources show identity, health, sync, and owned resources when available.
Select **Refresh** to query the linked Application again.
Use **Back to components** to return to the same environment.

### Compare component YAML

As a project Maintainer, select **Compare YAML** on a component page.
Select **Diff**, **Live YAML**, or **Desired YAML**.
The comparison uses ArgoCD's cached reconciliation data for the selected environment.
The page shows the reconciliation time.
DurpDeploy masks Secret and ConfigMap values, literal environment values, and recognized credential fields.
The YAML omits runtime status, annotations, and managed fields.
The diff shows changes ArgoCD reports as drift.
Displayed values come from the masked Live and Desired YAML.
If the diff is unavailable, inspect the Live and Desired YAML.

## Request synchronization

1. If no release exists, create a release label on the **Releases** page.
2. On the project, select **Deploy…** (or **Deploy to `<environment>`**).
3. Select the release and environment.
4. Select **Review deployment**.
5. Review the Application, destination, and source revision.
6. Select **Deploy** or **Request Approval**.
7. If approval is required, approve the deployment through the existing workflow.
8. Open the deployment to read its ArgoCD acknowledgement and verification result.

The DurpDeploy release records provenance and supplies verification variables.
It does not replace the ArgoCD source.
The source revision identifies the exact code version for the request.
The identifier does not describe the code changes.
Match it to the intended version in your deployment request or release notes.
If you cannot confirm the version, cancel and ask your platform team.
The release page links to Application sync history and shows its latest recorded sync revision.
An unused release label states that no Application sync has been requested.
Select **New Release** from the release list to open the creation form.
On a phone, release cards show complete labels.
Creating a label does not change Application code.
Review the source revision before requesting another sync.
For linked projects, the creation form asks for a release label.
Expand **Source details (optional)** to record source identifiers for the release.
Select **Refresh saved values** to refresh DurpDeploy snapshots and any attached package.
This action does not synchronize the Application.
Expand **Saved steps for separate release scripts** only when you need to inspect those snapshots.
DurpDeploy release scripts do not run for this operation.
ArgoCD can run hooks defined by the Application.
Environment verification runs after the matching ArgoCD operation succeeds.

The standard web Deploy form opens Application review for a linked project.
For a separate script deployment, select **Run release scripts** on the shared Deploy form.
That action opens the regular script deployment form.
The generic deployment API continues to create script deployments.
Use the ArgoCD sync API for Application synchronization.

The request captures the Application UID, destination, configuration fingerprint, and resolved source revisions.
DurpDeploy checks that identity and configuration before submission.
An external change can block a pending request.
Confirm the connection again before using a changed Application or destination.

Pinned manual syncs must comply with ArgoCD automation and source policies.
If auto-sync prevents the pinned request, DurpDeploy reports the restriction.
DurpDeploy does not change automation settings or publish source commits.
ArgoCD administrators and automation can still perform operations outside DurpDeploy.

Pruning remains disabled in DurpDeploy requests.
DurpDeploy does not force field ownership.
Use the project's ArgoCD sync action for another synchronization request.
Generic deployment retry, re-run, and rollback actions cannot replay this operation.

If synchronization fails, read **Deployment messages** on the deployment page.
If ArgoCD cannot create the workload namespace, check the AppProject and destination cluster permissions.
Check **Review deployment** to see whether the plan can create the workload namespace.
For an existing Application source, check the Application's namespace creation settings in ArgoCD.
If the deployment plan predates namespace creation support, prepare a new package deployment.

## Cancellation and recovery

Cancel an unstarted request through its deployment.
If ArgoCD already created the workload namespace, cancellation leaves it in place.
Use **Cancel** to stop package setup before synchronization starts.
An unconfirmed create can finish after cancellation and leave the setup resource in ArgoCD.
Prepare a new deployment of the same package to use an Application created by the cancelled request.
If the create response was lost, DurpDeploy checks its recorded proof and frozen configuration.
DurpDeploy records the Application UID at recovery admission and requires it for subsequent deployments.
An Application create already in flight during an upgrade uses its original read-back behavior.
If an Application update is unconfirmed, cancellation waits for the update's outcome.
For a submitted request, cancellation waits for the matching ArgoCD operation to finish.
Cancellation does not undo applied changes.
DurpDeploy does not terminate an unrelated ArgoCD operation.

Submission acceptance and successful synchronization are separate states.
A lost response leaves submission unconfirmed until the matching operation is observed.
DurpDeploy resumes observation after a restart.
It does not submit an unconfirmed operation again.
An unconfirmed operation keeps the deployment queue blocked.
Inspect ArgoCD before resolving an uncertain external operation.
Do not treat a network timeout as proof that cluster writes stopped.

Unlinking retains the Application and workloads.
An unsettled operation blocks unlinking or changing the connection identity.
Retained sync history prevents project and release deletion.
The connection prevents deletion of its bound environment.
Back up the database and matching encryption key before migration or key rotation.
The down migration refuses retained sync requests.
Use the Application's source and ArgoCD workflow for workload recovery.
External hook effects and deleted application data can require separate recovery.

## Manage package workloads and configuration from Git

DurpDeploy manages project steps and managed ArgoCD package Applications from one project Git source.
Existing external ArgoCD Applications stay outside Git ArgoCD management.
Store non-secret ArgoCD settings in `.durpdeploy/argocd.yaml`.
Set `folder` to use another directory inside the repository.
This file coexists with `.durpdeploy/steps.yaml` inside the same manifest folder.

```yaml
version: 1
workload_path: workloads
manifest_path: .
targets:
  dev:
    manifest_path: overlays/dev
  prod:
    manifest_path: overlays/prod
```

Set `workload_path` to a dedicated repository directory for workload YAML or Helm charts.
When omitted, `workload_path` defaults to `workloads`.
Do not point `workload_path` at `.`, `.durpdeploy`, or the configured `folder`.
Set `manifest_path` for the default path inside `workload_path`.
Use `targets` to set a per-environment `manifest_path` for existing authorized package targets.
Do not store secrets, ArgoCD API tokens, TLS certificates, or Git credentials in Git.
Git edits cannot create ArgoCD instances, modify target grants, or bypass approval gates.

DurpDeploy rejects unknown fields, YAML aliases, symlinks, submodules, path traversal, and oversized files.
The limits are 64 KiB for `argocd.yaml`, 256 workload files, and 2 MiB of combined workload content.
DurpDeploy validates repository files strictly as data without running repository hooks or scripts.

### Connect and approve a Git revision

1. Open **Project Settings** (`/projects/{id}/edit`) and expand **Git**.
2. As a Project Administrator, enter the HTTPS repository URL, branch, and optional manifest folder.
3. For a private repository, expand **HTTPS credentials** and enter a username and password or access token.
4. Select **Save Git Source**.
5. Select **Check Git Now** to schedule an immediate check, or wait for the next periodic poll.
6. Select **Refresh Git Status** to load the latest staged revision.
7. Review step changes, ArgoCD target changes, file diffs, and workload inspections.
8. If the preview lists modifications or removals, select **Confirm replacements and removals**.
9. Select **Approve Git Revision** to apply the pinned commit SHA atomically.

The **ArgoCD** page shows a summary of the configured project Git source and links to **Project Settings → Git**.
Preview diffs redact Kubernetes Secret manifests so Viewers cannot read Secret data.
Non-author readers see file change metadata without raw workload diffs.
Transient fetch errors keep the last staged preview and report the error.
An invalid commit clears the pending preview and preserves the applied state.
If someone changes a target `manifest_path` manually after approval, DurpDeploy reports drift.

Creating a release freezes the applied Git commit SHA, repository URL, and workload archive.
Later Git commits do not alter existing releases or in-flight ArgoCD deployments.
Refreshing a release captures the current applied Git snapshot.

When you add a target, check that its effective `manifest_path` selects workloads in the Git repository.
If the path is invalid, update `argocd.yaml` and review the new commit before deploying to that target.
When you need the new commit in an existing release, refresh the release after approval.

Disconnecting the Git source stops polling and deletes stored Git credentials.
Existing ArgoCD targets, frozen release snapshots, published charts, and deployment history remain intact.

### Export configuration to ZIP or Git

As a Project Administrator, open **Export** inside **Project Settings → Git**.
Select **Export ZIP** to download the current steps, `.durpdeploy/argocd.yaml`, and applied workload files.
Select **Push to Git repository** to commit current settings and workloads to a new branch.

DurpDeploy pushes off the configured base branch and never overwrites existing branches.
Leave one-time credential fields blank to reuse saved credentials, or supply write credentials for that push only.
Enable **Create merge request automatically** to send GitLab merge-request push options.

## Public API

Use `/api/v1/admin/argocd/instances` to manage the catalog as a global administrator.
Register an instance with `name`, `url`, `token`, and optional `ca`.
Rename an instance with `PUT /{id}` and rotate an instance credential with `PUT /{id}/credentials/{credentialId}`.
Read the credential ID from `GET /{id}`.
Get `/{id}/clusters?credential_id={credential_id}` to list cluster names.
Post a grant to `/{id}/grants`.
Set `project_id`, `environment_id`, and `credential_id` on the grant.
Set the `application` fields `project`, `name`, and `destination`.
If the Application is outside `argocd`, set `application.namespace`.
Set the destination's `namespace` and either `server` or `name`.
When you send `name`, the response includes `cluster_name` and the resolved destination `server`.
Read instance grants with `GET /{id}`.
After you unlink a target, remove its grant with `DELETE /{id}/grants/{grantId}`.
Use `DELETE /{id}` to remove the instance and its unused grants.
Unlink every target before deleting the instance.

Use `/api/v1/projects/{id}/argocd` as the endpoint prefix.
For a migrated target, legacy clients may send the exact saved settings with an empty token.
The response from legacy discovery contains only the granted Application.

Read `targets` from the dashboard to list configured environments.
Add `?environment_id={id}` to read or unlink a particular target.
When a project has one target, requests can omit the environment selector for reads.
When it has multiple targets, select an environment explicitly for connection reads, preparation, or unlinking.
Save a new target with `revision: 0` and its environment ID.

| Method | Suffix | Result |
| --- | --- | --- |
| GET | Empty | Configured targets, selected destination status, resources, and recent sync requests |
| GET | `/deployments/{resourceName}?environment_id={id}` | Rollout, container, and owned pod details for a tracked Deployment |
| GET | `/resources?environment_id={id}&group={group}&kind={kind}&name={name}` | Live details for a tracked resource in the destination namespace. Omit `group` for core resources. |
| GET | `/resources/manifest?environment_id={id}&group={group}&kind={kind}&name={name}` | Redacted live YAML, desired YAML, and diff. Requires effective Maintainer access. |
| GET | `/connection` | Connection metadata or `null` |
| GET | `/instances` | Instance grants available to this project |
| GET | `/application` | Package Application settings without credentials |
| PUT | `/application` | Save package Application configuration without external writes |
| POST | `/application-plan` | Pull, validate, and freeze a release package |
| PUT | `/connection` | Validate and save an existing Application connection |
| DELETE | `/connection?environment_id={id}&revision={revision}` | Unlink the environment target and retain workloads |
| POST | `/applications` | Check the existing Application for a selected grant |
| GET | `/sync-plan` | Current destination and resolved source revisions |
| POST | `/sync` | Create an approval-controlled synchronization deployment |
| GET | `/syncs/{deploymentId}` | Frozen destination, revisions, and operation acknowledgement |

Use `/api/v1/projects/{id}/steps/git-*` to manage the unified project Git source for both steps and ArgoCD workloads.
See `docs/git-steps.md` for the `/steps/git-source`, `/steps/git-check`, `/steps/git-preview`, `/steps/git-import`, `/steps/git-export`, and `/steps/git-export/push` endpoints.

Read `GET /instances` to find the grant's ID.
Use the grant's ID as `instance_target_id` when you create the connection.

Use an unscoped global administrator token to authorize and save with `new_target`.
Set `instance_id`, `credential_id`, and `application` inside `new_target`.
Set `application.destination.name` to a registered cluster name.
Set `application.destination.namespace` to the workload namespace.
If the Application is outside `argocd`, set `application.namespace`.
Use the same `new_target` fields for `PUT /application` and `PUT /connection`.
DurpDeploy saves the grant and binding in one transaction.

```json
{"revision":0,"environment_id":1,"instance_target_id":"00000000-0000-4000-8000-000000000001"}
```

For package mode, send these fields to `PUT /application`:

```json
{"revision":0,"environment_id":1,"instance_target_id":"00000000-0000-4000-8000-000000000001","manifest_path":"manifests"}
```

Use a path as the variable name when creating or updating a project variable.
For example, send `{"name":"image.tag","value":"1.2.3"}` to `POST /api/v1/projects/{id}/variables`.

Send `{"release_id":123,"environment_id":1}` to `POST /application-plan`.
Read `warnings` for prerequisites that ArgoCD could not verify.
On a scoped permission denial, the API returns `422` with `permission.resource`, `permission.action`, and `permission.object`.
Copy `id` as `plan_id`, plus `release_id`, `environment_id`, `connection_revision`, and `fingerprint`, to `POST /sync`.
Package mode requires `plan_id` and does not use `/sync-plan`.
The response includes `action`, destination, checksums, source version, and the redacted resource inventory.
Use the usual deployment approval, status, log, and cancellation endpoints.
Use `Idempotency-Key` for deployment requests.

The private source uses Basic authentication at `/argocd/sources/{sourceKey}/index.yaml` and its chart URLs.
It does not accept user sessions or API tokens.
Keep the generated source credential in ArgoCD's repository configuration.

Certificate verification failures return `422` with certificate guidance.
Other connection availability failures return `503`.

For existing-source mode, read `/sync-plan` before creating a sync request.
Copy its bound environment, connection revision, fingerprint, and source revisions into the request.
Use the top-level `fingerprint` as the plan proof.
The nested `snapshot.fingerprint` identifies the Application configuration and is not the plan proof.
Connection changes invalidate old plan proofs, including unlink and reconnect.

```json
{"release_id":1,"environment_id":1,"connection_revision":1,"fingerprint":"PLAN_FINGERPRINT","revisions":["RESOLVED_SOURCE_REVISION"]}
```

Send `Idempotency-Key` when creating a sync request.
Reuse the key and body when retrying that API request.
An idempotent replay does not submit another ArgoCD operation.

Maintainers can edit connections and discover Applications.
Deployers can request synchronization within project and token limits.
Viewers can read redacted connection and status metadata.
Browser writes require CSRF protection.

ArgoCD behavior follows its [Application API](https://github.com/argoproj/argo-cd/blob/v3.6.1/server/application/application.proto).
Read [ArgoCD RBAC](https://argo-cd.readthedocs.io/en/release-3.6/operator-manual/rbac/) for scoped permissions and revision policies.
