# Authorization regression matrix

Use these tests to verify the public API and browser authorization boundaries.
The tests use synthetic users and migrated test databases.
See [roles](roles.md) for the required permissions.

| Request | Principal and transport | Expected result | State and audit checks | Test |
| --- | --- | --- | --- | --- |
| `GET /api/v1/projects/{id}/releases/{relId}` and `GET /api/v1/projects/{id}/variables/{varId}` | Admin and nonmember with bearer tokens | Allow the admin on the owning project. Return 403 for the nonmember on that project. Return 404 for a mismatched parent and child. | Reads and denied requests add no write audit records. | `TestForeignProjectResourcesAPIWebE2E` |
| `DELETE /api/v1/projects/{id}/releases/{relId}` and `PUT /api/v1/projects/{id}/variables/{varId}` | Authorized project maintainer with a bearer token and foreign child ID | Return 404. | Preserve the foreign release and variable. Add no write audit records. | `TestForeignProjectResourcesAPIWebE2E` |
| `GET /api/v1/deployments/{id}`, log history, export, and SSE | Admin and nonmember with bearer tokens. Browser sessions for export and SSE. | Return 200 for the admin and 403 for the nonmember. Omit the foreign log from the denial. | Add no write audit records. | `TestForeignProjectResourcesAPIWebE2E` |
| `PUT /projects/{id}` and `PUT /api/v1/projects/{id}` | Admin using a session cookie or bearer token | Reject missing, incorrect, and other-session CSRF values for form and HTMX requests. Accept a matching token for each browser request. Accept a bearer request without CSRF. | Verify the project name and the number of audit records after each browser request. | `TestProjectMutationBindsCSRFToSessionAPIWebE2E` |
| Project and admin writes | Viewer, deployer, maintainer, and admin with session cookies and bearer tokens | Apply the global role, project role, and token scope. Show the toast for rejected viewer HTMX writes. | Preserve denied state. Verify the actor, action, and entity for permitted writes. | `TestPermissionRolesForgedBrowserAndAPIWritesE2E`, `TestRouteAuditAuthorizationAPIWebE2E` |
| Project resource reads and writes | Global and project-scoped bearer tokens | Apply user, membership, and token role limits. | Verify response statuses for allowed and denied requests. Use the created resource ID for updates and deletes. | `TestPermissionRolesAPIProjectTokenMatrixE2E` |
| Open deployment log streams | Project member or scoped token before and after revocation | Close the open stream after reauthorization fails. | Verify that the fixture's existing stream ends. | `TestOpenLogStreamRevocationAPIWebE2E`, `TestProjectTokensStreamReauthorizationAPIE2E` |
| Artifact gate download | Viewer with project membership or deployer outside the project | Reject both callers. | Verify approved operator cancellation. Return 409 for a later approval request. | `TestArtifactGateCancellationAndAccessE2E` |
| Browser navigation and authentication | Browser sessions with valid, expired, or changed privileges | Remove viewer write controls and require authentication after expiry. | Check rendered navigation and role changes. | `TestRolePermissionsBrowserE2E`, `TestPageNavigationExpiredSessionBrowserE2E`, `TestRoleChangeRevocationBrowserE2E` |

Run the two focused public-endpoint cases from a prepared checkout.
The named test runner fails if either case is absent.

```bash
make templ-generate swagger-ui-copy
tests='TestForeignProjectResourcesAPIWebE2E|TestProjectMutationBindsCSRFToSessionAPIWebE2E'
bash scripts/run_named_go_tests.sh --race --timeout 4m \
  --packages ./internal/handler/api --tests "$tests" --require "$tests"
```

Use the `auth-mfa-sqlite` job commands for MFA coverage in a disposable test environment. [GitLab test jobs](../.gitlab/ci/test.yml)
Use the [agent transport checks](transport-security.md) for the separate mTLS listener.
Track additional routes and authentication cases in the [authorization coverage issue](https://gitlab.durp.info/durfy/apps/durpdeploy/-/work_items/45).
