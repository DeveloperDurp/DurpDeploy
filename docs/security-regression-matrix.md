# Authorization regression matrix

Use these tests to verify the public API and browser authorization boundaries.
The tests use synthetic users and migrated test databases.
See [roles](roles.md) for the required permissions.

| Request | Principal and transport | Expected result | State and audit checks | Test |
| --- | --- | --- | --- | --- |
| Registered protected reads and writes | Anonymous browser, API, chart source, and agent requests | Redirect browser requests to login. Return 401 for API, chart source, and agent requests. | Require an audit action or a documented exception for each write. | `TestRegisteredReadsHaveAuthentication`, `TestRegisteredWritesHaveAuditAndAuthentication` |
| Registered application writes | Viewer with a valid cookie and CSRF token or bearer token | Return an HTMX danger toast without a swap or URL change. Return an HTML 403 with a back link for ordinary forms. Return an API 403 for bearer requests. | Add no successful write audit records. | `TestRegisteredWritesRejectViewers` |
| `GET /api/v1/projects/{id}/releases/{relId}` and `GET /api/v1/projects/{id}/variables/{varId}` | Maintainers of the owning project and a different project with bearer tokens | Allow the owning maintainer. Return 403 for the other maintainer on that project. Return 404 for a mismatched parent and child. | Reads and denied requests add no write audit records. | `TestForeignProjectResourcesAPIWebE2E` |
| `DELETE /api/v1/projects/{id}/releases/{relId}` and `PUT /api/v1/projects/{id}/variables/{varId}` | Maintainers of both projects with bearer tokens | Deny the other maintainer with 403 for the foreign project and 404 for a mismatched parent. Allow the owning maintainer on the same resources. | Preserve the release and variable after denials. Add one audit record for each permitted mutation. | `TestForeignProjectResourcesAPIWebE2E` |
| `GET /api/v1/projects/{id}/releases/{relId}/artifact` | Maintainers of both projects with bearer tokens | Return the existing pin to the owning maintainer. Deny access on the foreign project. Return 404 for a mismatched parent. | Preserve the pin after the denied release deletion. | `TestForeignProjectResourcesAPIWebE2E` |
| `GET /api/v1/deployments/{id}`, log history, `/logs/{logId}`, export, and SSE | Maintainers of both projects with bearer tokens. Browser sessions for export and SSE. | Return 200 for the owning maintainer and 403 for the other maintainer. Return 404 for a log ID paired with the wrong deployment. Omit the foreign log from each denial. | Add no write audit records. | `TestForeignProjectResourcesAPIWebE2E` |
| `PUT /projects/{id}` and `PUT /api/v1/projects/{id}` | Admin using a session cookie or bearer token | Reject missing, incorrect, and other-session CSRF values for form and HTMX requests. Accept a matching token for each browser request. Accept a bearer request without CSRF. | Verify the project name and the number of audit records after each browser request. | `TestProjectMutationBindsCSRFToSessionAPIWebE2E` |
| Project and admin writes | Viewer, deployer, maintainer, and admin with session cookies and bearer tokens | Apply the global role, project role, and token scope. Show the toast for rejected viewer HTMX writes. | Preserve denied state. Verify the actor, action, and entity for permitted writes. | `TestPermissionRolesForgedBrowserAndAPIWritesE2E`, `TestRouteAuditAuthorizationAPIWebE2E` |
| Project resource reads and writes | Global and project-scoped bearer tokens | Apply user, membership, and token role limits. | Verify response statuses for allowed and denied requests. Use the created resource ID for updates and deletes. | `TestPermissionRolesAPIProjectTokenMatrixE2E` |
| Project reads and open deployment log streams | Project member or scoped token before and after revocation | Deny new requests after revocation. Close open streams on reauthorization failure. | Verify that each fixture stream ends within its configured limit. | `TestProjectTokensScopeAuditAndRevocationAPIE2E`, `TestOpenLogStreamRevocationAPIWebE2E`, `TestProjectTokensStreamReauthorizationAPIE2E` |
| Artifact gate download and review, approval, and deployment cancellation | Maintainers of each project, a global viewer with a maintainer membership, and an admin bearer token scoped to the other project | Return the artifact only to the owning maintainer among the tested members. Deny cross-project review, approval, and cancellation. Enforce the global viewer ceiling. Allow the owning maintainer to cancel. | Preserve the gate and deployment after denials. Add no decision or cancellation audit entries for denials. Attribute the permitted cancellation to the maintainer and project. | `TestArtifactGateCancellationAndAccessE2E`, `TestArtifactGateApproveExactBytesE2E` |
| Browser navigation and authentication | Browser sessions with valid, expired, or changed privileges | Remove viewer write controls and require authentication after expiry. | Check rendered navigation and role changes. | `TestRolePermissionsBrowserE2E`, `TestPageNavigationExpiredSessionBrowserE2E`, `TestRoleChangeRevocationBrowserE2E` |
| `POST /logout`, `GET /projects`, and `GET /api/v1/projects` | Active, expired, logged-out, and separate valid sessions. Independent bearer token. | Reject expired and logged-out sessions. Accept the other session and bearer token. | Delete the logged-out session. Record one logout with the correct actor and subject. | `TestBrowserSessionRevocationAPIWebE2E` |
| MFA, OIDC, and passkey journeys | Disposable browser credentials and API tokens | Apply challenge and role requirements. Reject callback replay and reauthentication with a different identity. | Check factor persistence, session revocation, and audit attribution. | `TestTransportMFACookiesAPIWebE2E`, `TestOwnPasskeyWarningsAPIWebE2E`, `TestOIDCNavigationBrowserE2E`, `TestOIDCCallback_rejectsReplayAfterIssuingOneSessionAndAudit`, `TestOIDCCallback_appliesConfiguredViewerRoleMapping`, `TestOIDCReauthCallback_rejectsDifferentSessionUserOrSubject`, `TestOIDCCallbackRoleChangeRevokesExistingSession` |
| Access groups, project assignments, and OIDC mappings | Global admin, project admin with global maintainer role, non-admin users, and tokens with explicit role ceilings | Allow global admins to manage access groups and mappings. Reject explicit-ceiling tokens on `/api/v1/access-groups*` with 403. Resolve effective project roles as the highest active grant intersected with global role and token ceiling. | Verify audit attribution and immediate removal when mappings are disabled or deleted. | `internal/handler/access_groups_test.go`, `internal/handler/api/access_groups_e2e_test.go` |
| Execute-only API tokens | `scope: "execute"` tokens in global, scoped, and pinned runbook modes | Enforce the deny-by-default execution allowlist. Reject authoring, secret/script reads, `/api/v1/lint`, and unrelated execution access with 403. | Verify expiry enforcement, stream closure on revocation, and execution-owner binding. | `internal/auth/token_execute_test.go`, `internal/handler/api/execute_tokens_e2e_test.go` |
| Admin management of non-admin user preferences and tokens | Global admin sessions, unrestricted global admin tokens, restricted/scoped admin tokens, and non-admin callers | Allow global admins with a session or unrestricted global token to manage other non-admin users only. Reject targeting self or other admins, non-admin callers, and scoped or ceiling tokens with 403. | Verify target-user permission bounds and audit entries. | `internal/handler/api/admin_user_settings_e2e_test.go` |

The route tests enumerate the registered router with `chi.Walk`.
Each route inherits the authentication check for its transport.
Each application write also inherits the viewer rejection checks for its transport.
The named resource tests check additional role, ownership, and scope rules on live fixtures.
Those tests cover the listed resource families and permission changes.
The exception maps name each public login, discovery, health, and documentation route.
The static asset handler is public for every registered method.
Agent authentication uses the separate listener and its own transport checks.
Viewer exceptions cover personal security settings, own display preferences (`/settings/profile` and `PUT /api/v1/users/me/preferences`), logout, own password changes, and read-only lint.
The session, password, factor, and lint tests cover those exceptions.

## Coverage gaps

The route-wide test uses placeholder IDs to exercise the authentication boundary.
The named cases exercise ownership and roles for the routes in the table.
Browser deployment status and artifact-gate list routes have anonymous checks and lack matching-role ownership cases.
`TestProjectTokensRolesAPIE2E` checks related API deployment access with project-scoped tokens.
The agent route inventory checks anonymous rejection.
Separate transport suites exercise mTLS credentials and agent claims.

Run the focused public-endpoint cases from a prepared checkout.
The named test runner requires a passing event for each case.

```bash
make templ-generate swagger-ui-copy
tests='TestForeignProjectResourcesAPIWebE2E|TestProjectMutationBindsCSRFToSessionAPIWebE2E|TestBrowserSessionRevocationAPIWebE2E'
bash scripts/run_named_go_tests.sh --tags e2e --race --timeout 4m \
  --packages ./internal/handler/api --tests "$tests" --require "$tests"
routes='TestRegisteredReadsHaveAuthentication|TestRegisteredWritesHaveAuditAndAuthentication|TestRegisteredWritesRejectViewers'
bash scripts/run_named_go_tests.sh --race --timeout 4m \
  --packages ./internal/audit --tests "$routes" --require "$routes"
```

Use the `auth-mfa-sqlite` job commands for MFA coverage in a disposable test environment. [GitLab test jobs](../.gitlab/ci/test.yml)
See the targeted session and login regressions for recovery-code regeneration, concurrent password reset, and cross-site login. [#168](https://gitlab.durp.info/durfy/apps/durpdeploy/-/issues/168), [#169](https://gitlab.durp.info/durfy/apps/durpdeploy/-/issues/169), [#171](https://gitlab.durp.info/durfy/apps/durpdeploy/-/issues/171)
Use the [agent transport checks](transport-security.md) for the separate mTLS listener.
Update this matrix when a route adds a distinct authorization rule.

## Secret and artifact boundaries

Use fixture credentials and isolated directories for these checks.
Real interpreter tests use a container runtime.
Protocol tests drive authenticated agent HTTP with test events.

| Boundary | Fixture and assertions | Tests |
| --- | --- | --- |
| Server interpreter output | Run Bash, Python, and PowerShell in server containers. Check JSON history, text export, live structured SSE, plain SSE, NDJSON, and browser replay. Check anonymous denials. | `TestSecretCanaryInterpretersAPIWebE2E` |
| Agent interpreter output | Run Bash, Python, and PowerShell with the pinned agent image over mTLS. Check log history, exports, replay, and agent diagnostics for synthetic credential fragments. | `TestAgentContainerAPIE2E` |
| Stream and persistence boundaries | Check overlapping literals and every byte split of a short literal. Check multiline output, empty writes, ordered output frames, and terminal flush. Verify encrypted agent tails, restart recovery, and published logs. | `TestScrubPartsRedactsLiteralsAtEverySplit`, `TestBroadcastWriterHoldsMultilineSecretPrefixAcrossWrites`, `TestPodmanLogFramesPreserveRedactionAcrossStreams`, `TestRemoteLogsRedactSplitSecretBeforeStorageAndBroadcast`, `TestSplitCredentialRedactionAPIWebE2E` |
| Repository credentials and URL rejection | Use a synthetic bearer credential with a private HTTPS fixture. Check successful download and upstream authentication failure. Check the API, browser, and diagnostics with synthetic secrets in request bodies, headers, and query strings. Preserve the saved source and clear unsafe URLs from the rejected form. | `TestArtifactCredentialRejectionDiagnosticsE2E`, `TestArtifactCredentialRotationE2E`, `TestPackageRepositoryBrowserE2E` |
| Artifact access | Use real project and artifact IDs. Check matching-role project denials, viewer limits, and authorized artifact reads. | `TestArtifactAPIEnforcesProjectAndViewerBoundaries`, `TestForeignProjectResourcesAPIWebE2E`, `TestArtifactGateCancellationAndAccessE2E` |
| ZIP entry validation and staging uploads | Check the shared ZIP validator and extractor for traversal, absolute paths, symlink entries, and tree collisions. Check the staging reader for unsafe archive entries and the agent upload API for rejection before publication. | `TestExtractZIPRejectsUnsafeEntries`, `TestValidateZIPRejectsSizeAndTreeCollisions`, `TestSnapshotRejectsUnsafeArchives`, `TestAgentStagingRejectsUnsafeUpload` |
| Archive resource limits and deployment cleanup | Exercise small bounded archives through the API and browser. Reject overlong paths and excess metadata during deployment preparation. Verify unchanged pending pins, workspace entries, and an adjacent test-owned file. Check staging upload and download limits with authenticated requests. | `TestConfiguredArtifactSafetyAPIWebE2E`, `TestConfiguredArtifactSafetyBrowserE2E`, `TestArtifactsAPIWebContainerE2E`, `TestConfiguredSnapshotLimits`, `TestConfiguredStagingArchiveHTTP` |
| Artifact transport | Preserve private HTTPS access. Check source validation, reserved destination ranges, mixed DNS results, validated-address dialing, redirect boundaries, HTTPS downgrade rejection, and disabled environment proxies. | `TestRepositoryValidateForSave`, `TestRepositoryAddressesAllowPrivateServices`, `TestRepositoryAddressesRejectUnsafeRanges`, `TestRepositoryDialRejectsMixedDNSAnswers`, `TestRepositoryDialPinsValidatedIPAcrossRebinding`, `TestProductionClientEnforcesRedirectBoundary`, `TestProductionClientRejectsHTTPSDowngradeOnSameAuthority`, `TestProductionClientIgnoresEnvironmentProxies` |

The redaction tests cover literal secrets and configured credential patterns.
Encoding, decoration, and transformation fall outside this redaction contract.
Use `scripts/e2e_artifacts.sh` to run the named server and archive cases.
GitLab runs the agent container test with the locked agent image.
