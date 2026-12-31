# NIST 800-53 control mapping

Scope: the LIR service, its ARIN worker and web app, the organization records they use,
and the shared mechanisms they rely on. **It does not cover the rest of DCIM**; see the [scope note](README.md).

| Status | Meaning |
|---|---|
| Implemented | Code does it and an automated test shows it, within the scope stated in the row |
| Partial | Some of it is implemented or tested; the gap is named |
| Planned | Not implemented |
| Inherited | Provided by the environment; nothing in this repository shows it |

Paths are relative to `packages/otter-go`, unless they start with `packages/`,
`deploy/` or `.github/`. Gaps link to entries in [POAM.md](POAM.md). Tests ending in
`_Live` need a database; CI runs them in the step "Live Postgres tests" of
[`ci.yml`](../../.github/workflows/ci.yml) and fails if one is skipped.

## Access control

| Control | Status | Code | Tests | Gaps |
|---|---|---|---|---|
| AC-2 Account management | Partial | `internal/auth/middleware.go`, `internal/auth/console.go` | `TestDisabledUser_LosesEverySignIn`, `TestDispatch_InactiveAuditedAndNotCached`, `TestRestrictedRole_Live` | LIR-05 |
| AC-3 Access enforcement | Partial. All 20 LIR routes check a capability; requests and allocations also check the organization, and pool changes and decisions (approve, reject, confirm a return, retry ARIN; also approve and reject of NIC forms) need the capability without a scope. A scope without a target matches nothing. A limited user can name only a site in scope in a request, and create sites only in regions in scope. The list of blocks for a pool shows only fabrics that the user can read; adding a block by its ID does not check that. Users see and update only the organizations in their scope; creating or deleting one, and changing its name, its ARIN handle or the organization of a site, needs the capability without a scope. Clearing an ASN owner that the user cannot see is refused; other ASN changes are not limited by organization. A confirmed return deletes the former tenant's block in the same step; blocks returned before migration 00072 stay until someone deletes them | `internal/lir`, `internal/nicreg`, `internal/organization`, `internal/sites`, `internal/bgp/mutations.go`, `internal/auth/scope.go`, `cmd/lir/main.go`, `packages/heron/api_token.go`, `cmd/otter-go-migrate/migrations/00072_lir_return_releases_block.sql` | `TestResponses`, `TestSubmit_OrgScopeRejectsOutOfScope`, `TestDecisions_NeedUnlimited`, `TestDecisionScope_Live`, `TestSubmit_SiteScope`, `TestSiteOwnerAndRegion`, `TestUpdate_NameAndArinNeedUnlimited`, `TestOwnerFields_Live`, `TestScopeWithoutTarget`, `TestScopeWithoutTarget_Live`, `TestIngestScope`, `TestListAllocations_OrgScopeFiltersDown`, `TestVerifying_ScopeQueryErrorFailsClosed`, `TestIdpMappingQueryErrorFailsClosed`, `TestPoolChanges_LimitedVersusUnlimited`, `TestPoolScope_Live`, `TestAvailableSupernets_Denied`, `TestAvailableSupernets_FabricScope`, `TestAvailableSupernets_Live`, `TestScopedOrganizationFilter`, `TestOrganizationScope_Live`, `TestAsnOwner_Live`, `TestReturnReleasesBlock_Live` | LIR-22, LIR-23, LIR-26, LIR-27, POAM-032, POAM-034, POAM-035, POAM-039 |
| AC-3 for the LIR console tool | Implemented. `otter-go` accepts it on five calls only, and not at all by default | `internal/auth/console_lir.go` | `TestLIRTool_ReachesOnlyFiveRoutes`, `TestLIRAudience_RefusedElsewhere`, `TestLIRAudience_UnsetRefusesEverywhere`, `TestBinaries_Live` | |
| AC-4 Information flow | Partial. `wren` passes on listed API calls only and refuses non-canonical paths; `finch` passes `/lir` to `wren` and the LIR API to `lir`, and refuses LIR API calls that arrived under `/t/dcim/`. Any pod in the cluster can reach the LIR API through `finch`; `lir` authenticates and authorizes every call. Network policies are rendered, without an automated test on a cluster | `packages/wren/nginx/wren.conf.template`, `deploy/helm/dcim/templates/networkpolicy.yaml`, `deploy/helm/dcim/templates/finch-locations.yaml` | `packages/wren/tools/check-served.sh`, run in CI on the image; `deploy/docker/check-finch-locations.sh`, run in CI | LIR-03, LIR-15 |
| AC-5 Separation of duties | Partial. Deciding on LIR requests, returns, ARIN retries and NIC forms needs an unlimited grant, so a user whose grant is limited to an organization cannot decide. The account that made a LIR request, or created or submitted a NIC form, cannot approve it, however the user signs in. Nobody can approve a NIC form that was submitted separately if the audit log does not show by whom. Confirming a return is not covered, and one person with two accounts is not detected | `internal/lir/approval.go`, `internal/nicreg/handler.go`, `internal/nicreg/registrations.go` | `TestDecisions_NeedUnlimited`, `TestDecisionScope_Live`, `TestApprove_OwnRequest`, `TestApprove_OwnForm`, `TestOwnRequest_Live` | LIR-23, POAM-031 |
| AC-6 Least privilege | Partial. Shared pools can be changed, and LIR requests, returns and NIC forms decided, only with an unlimited grant. A new API token with a `scope_json`, which would not be applied, is refused. The restricted database roles are optional. `dcim_lir` cannot delete supernets itself; a trigger with its owner's rights deletes only the block of the allocation being returned | `internal/lir/handler.go`, `internal/lir/approval.go`, `internal/nicreg/handler.go`, `internal/auth/handler_local.go`, `db/roles/lir-role.sql`, `cmd/otter-go-migrate/migrations/00072_lir_return_releases_block.sql` | `TestPoolChanges_LimitIsPerCapability`, `TestDecisions_NeedUnlimited`, `TestDecisionScope_Live`, `TestIssueToken_ScopeJsonRefused`, `TestRestrictedRole_Live`, `TestRestrictedRole_RefusesTheRest_Live`, `TestRoleScriptRerun_Live`, `TestReleaseRights_Live` | LIR-01, LIR-02, LIR-23, POAM-033 |
| AC-7 Unsuccessful logons | Partial. Applies to sign-in in `otter-go`, counted per process; `lir` has no sign-in | `internal/auth/login_limit.go`, `internal/clientip/clientip.go` | `TestLogin_LimitsGuessesAndAudits`, `TestLoginLimiter_AccountCeilingAndWindow`, `TestLogin_SourceAddressBehindProxy`, `TestFrom` | LIR-08 |
| AC-12 Session termination | Implemented for sign-out: both services refuse a revoked session | `internal/auth/handler_local.go`, `internal/auth/middleware.go` | `TestLogout_204AndRevokes`, `TestVerifying_RejectsRevokedJTI`, `TestRestrictedRole_Live` | |

## Audit

See [AUDIT_LOGGING.md](AUDIT_LOGGING.md).

| Control | Status | Code | Tests | Gaps |
|---|---|---|---|---|
| AU-2, AU-12 Event logging, record generation | Partial. All 12 LIR changes made through the API are recorded. The row of a confirmed return also covers the deletion of the supernet | `internal/audit/record.go`, `internal/lir` | `TestRestrictedRole_Live`, `TestBinaries_Live`, `TestPoolDelete_Live`, `TestReturnReleasesBlock_Live` | LIR-09, LIR-10 |
| AU-3 Record content | Partial. The row of a confirmed return names the block, its prefix and former holder, and whether the supernet was deleted | `internal/audit/record.go`, `internal/clientip/clientip.go`, `internal/lir/returns.go` | `TestRecord_WithUserPrincipal`, `TestRecord_CarriesConsoleSidAndJti`, `TestFrom`, `TestBinaries_Live`, `TestReturnConfirm_AuditNamesTheBlock`, `TestReturnReleasesBlock_Live` | LIR-08, LIR-11 |
| AU-4 Storage capacity | Partial. Rows for refused sign-ins are limited; storage is not monitored | `internal/auth/audit_local.go`, `internal/auth/console.go` | `TestLogin_FailureAuditIsBounded`, `TestDispatch_AuditsFailuresBoundedWithoutTokenData` | |
| AU-5 Response to failures | Partial. A failed write is logged; nobody is alerted. A NIC form is not submitted if its row cannot be written | `internal/audit/record.go`, `internal/nicreg/registrations.go` | `TestRecord_BackendErrorSwallowed`, `TestSubmitForm_NeedsAuditRow_Live` | LIR-09 |
| AU-9 Protection of audit information | Partial. Append-only triggers (no automated test); the optional role can only add rows | `cmd/otter-go-migrate/migrations/00050_audit_log_immutable.sql`, `db/roles/lir-role.sql` | `TestRestrictedRole_RefusesTheRest_Live` (role only) | LIR-01 |
| AU-10 Non-repudiation | Partial. Embedded, `wren` checks before every change that the user is still the one on screen | `packages/wren/src/api/client.rs` | `packages/wren/tests/client.rs`, `packages/wren/tests/browser/run.sh`, both in CI | LIR-18 |
| AU-11 Retention | Planned. Rows are kept; there is no retention setting or export | | | |

## Identification and authentication

| Control | Status | Code | Tests | Gaps |
|---|---|---|---|---|
| IA-2 Users | Partial. `lir` accepts session tokens, API tokens and console assertions, and refuses all other requests. How users prove who they are is up to the identity provider | `internal/authwire/authwire.go`, `internal/auth` | `TestResponses`, `TestBuild_ConsoleModes`, `TestConsoleSignIn_Live` | |
| IA-2(12) PIV credentials | Partial. The assertion's `acr` must be a configured value | `internal/auth/console.go` | `TestConsoleVerify_Rejections`, `TestConsoleVerifier_DevACRRequiresFlagAndIsNotMFA` | POAM-028 |
| IA-5 Authenticators | Partial. API tokens are looked up by hash; the restricted roles are created without a password | `internal/auth/api_token.go`, `db/roles/lir-role.sql` | `TestApiTokenBearer_RejectsInactiveOwner`, `TestRestrictedRole_Live` | LIR-02, LIR-04, LIR-12, LIR-13, LIR-20 |

## Configuration and supply chain

| Control | Status | Code | Tests | Gaps |
|---|---|---|---|---|
| CM-2, CM-6 Baseline, settings | Partial. The chart refuses several inconsistent settings; CI checks the refusal of an ingress path without a named controller, to a disabled component, and to `wren` outside `/lir`, and of values that lead the LIR API to `otter-go` or leave it out without `noLIR`. All LIR routes are checked. A path to `otter-go` that is not a valid Go regular expression is not refused; the chart prints a warning | `deploy/helm/dcim`, `internal/authwire/authwire.go` | `TestBuild_Refuses`, `TestBuildAuth_Issuer`, `TestFromEnv`; `deploy/helm/dcim/ci/check-lir-routes.sh`, run in CI; Helm steps in `ci.yml` | LIR-07, LIR-12 |
| CM-7 Least functionality | Implemented for `lir`: it serves the LIR API and health checks only. `otter-go` no longer serves the LIR API; its other functions are not assessed here | `cmd/lir/main.go`, `cmd/otter-go/main.go` | `TestRouteSet`, `TestNoLIRDependency`, `TestBinaries_Live` | |
| CM-8 Component inventory | Partial. Assessed only for blocks given out by LIR: a confirmed return removes the tenant's supernet from IPAM. Older returned blocks, DHCP, DNS, BGP and the record at ARIN are not covered | `internal/lir/returns.go`, `cmd/otter-go-migrate/migrations/00072_lir_return_releases_block.sql` | `TestReturnReleasesBlock_Live`, `TestReturnedBeforeFix_Live` | POAM-036, POAM-037, POAM-039 |
| SA-11 Developer testing | Partial. CodeQL does not analyze `otter-go` or `lir` | `.github/workflows/ci.yml`, `.github/workflows/codeql.yml` | | LIR-07 |
| SR-3, SR-11, SI-7 Supply chain, integrity | Partial. `wren`: lock file, SDK pinned to a commit, build tools checked against pinned digests, cargo-deny weekly and on changes | `packages/wren/tools/fetch-tools.sh`, `packages/wren/deny.toml`, `.github/workflows/cargo-deny.yml` | No committed test for a wrong digest | LIR-07 |

## System and communications protection, integrity

| Control | Status | Code | Tests | Gaps |
|---|---|---|---|---|
| SC-5 Denial of service | Implemented for `lir`: 1 MiB request bodies, read and idle timeouts, separate readiness connection. Partial in `otter-go`: the same timeouts, and after sign-in 1 MiB, or 16 MiB on eight import, ingest and DHCP scope routes | `cmd/lir/main.go`, `internal/httpx/server.go`, `internal/httpx/body.go`, `cmd/otter-go/limits.go` | `TestBodyLimit`, `TestNewServer`, `TestNewServer_UnfinishedBody`, `TestBulkRoutesExist`, `TestReadyz_Live` | LIR-21 |
| SC-7 Boundary protection | Partial. The worker accepts nobody. `lir` accepts `wren`, `finch` and the configured ingress controller, `wren` accepts `finch` and that controller. `finch` accepts every namespace, so any pod in the cluster can reach `lir` through it, whatever `lir.allowFrom` says. The chart refuses an ingress path while no controller is named; no automated test on a cluster | `deploy/helm/dcim/templates/networkpolicy.yaml`, `deploy/helm/dcim/templates/ingress.yaml` | Rendered in CI, with the refusal | LIR-03 |
| SC-8 Transmission | Partial. Console keys are fetched over HTTPS. TLS at the ingress and on the pod network is inherited | `internal/auth/consolejwks.go` | `TestJWKS_RequiresHTTPSOffLoopback` | LIR-06 |
| SC-12 Key management | Partial. Console keys and session keys can be rotated | `internal/auth/consolejwks.go`, `internal/authwire/authwire.go` | `TestJWKS_KidRotationAndRateLimit`, `TestVerify_AcceptsRotatedOldSecret` | LIR-04, LIR-12 |
| SC-13 Cryptographic protection | Planned. ES256 and HS256 are used, not from a validated module | | | LIR-06 |
| SC-18 Mobile code | Implemented for `wren`: a content security policy without `unsafe-inline` or `unsafe-eval` | `packages/wren/nginx/headers-standalone.conf`, `packages/wren/nginx/headers-embedded.conf` | `packages/wren/tools/check-served.sh`, `packages/wren/tests/browser/run.sh`, both in CI | LIR-15 |
| SC-23 Session authenticity | Partial. Audience, issuer, lifetime, reuse and CSRF header are checked. After sign-in, only paths of the LIR app are accepted as the page to return to | `internal/auth/console.go`, `packages/finch/src/lib/return-to.ts` | `TestConsoleVerify_Rejections`, `TestConsoleVerify_Replay`, `TestLIRAudience_KeepsOtherChecks`, `packages/finch/src/lib/return-to.test.ts` | LIR-05 |
| SC-28 Data at rest | Partial. The chart keeps the database logins of `lir` and the worker in Secrets. Storage and etcd encryption are inherited | `deploy/helm/dcim/charts/lir/templates/secret.yaml` | Rendered in CI | LIR-13 |
| SI-7 Integrity of LIR data | Partial. Assessed only for returns: a return and the deletion of its block happen together or not at all, and the block of an allocation that is not returned cannot be deleted | `cmd/otter-go-migrate/migrations/00072_lir_return_releases_block.sql`, `internal/lir/returns.go` | `TestReturnRefusedInUse_Live`, `TestReturnRaces_Live`, `TestReleaseRights_Live` | LIR-09 |
| SI-10, SI-11 Input, errors | Partial. Ids, address family and prefix lengths are validated; values the database cannot store give 422, conflicts a fixed text. The cause is logged with the request, without the refused values. A hidden organization gets the same answer as a missing one. Limits of a role assignment must have a valid target. Approvals run one at a time, and a range is not given out while another allocation from a source in the same fabric and VRF holds it | `internal/lir`, `internal/organization`, `internal/admin/assignments.go`, `internal/httpx/httpx.go` | `TestSubmit_RejectsV4PrefixOver32`, `TestCreatePool_RejectsBadFamily`, `TestGetPool_BadUUID`, `TestMapped`, `TestMapped_PgxValuesNotLogged`, `TestNameRequests`, `TestUnstorableValues_Live`, `TestConflicts_Live`, `TestGet_OutOfScopeIs404`, `TestUpdate_OutOfScopeIs404`, `TestCreateAssignment_ScopeTargets`, `TestApprovalRace_Live`, `TestReturnedBeforeFix_Live` | LIR-21, LIR-25, POAM-038 |

## Privacy

| Control | Status | Code | Tests | Gaps |
|---|---|---|---|---|
| PT-2, PT-3 Personal data: authority, purpose | Planned. Access to organization contacts is limited by scope; authority and purpose are not documented | `internal/organization/handler.go` | `TestOrganizationScope_Live` (access only) | LIR-24 |

## Evidence still needed from outside this repository

- The production `acr` value, and the console gateway's framing policy and header
  handling.
- Encryption of the pod network, PostgreSQL connections, storage and etcd.
- Export of the audit log to a SIEM or write-once store.
- Approval of the `wren` base image.
- A repeatable test of install, upgrade, rollback and network policies on a cluster
  with a real ingress controller. They were tried once by hand before chart 0.7.0, without one.
  For 0.7.0, the upgrade from 0.6.1, the rollback, a refusal by the chart and a site that
  reaches LIR only through `finch` were tried by hand on 2026-12-28 and 29, on single-node
  k3s with Traefik and with network policies enforced. Limits: arm64, `otter-go` and `lir`
  on a public base image instead of the Iron Bank one, no ingress-nginx, no console mode.
  No site has run 0.7.0, and there was no pilot.
- Embedded mode with the real console, including a change of user.
- A privacy assessment of the organization contacts, or the decision that none is needed.
