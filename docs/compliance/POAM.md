# Plan of action and milestones

Gaps in the LIR service, its ARIN worker and web app, the organization records they
use, and the shared mechanisms they rely on. POAM-029 and POAM-030 are about the asset
inventory. This is not a list for the whole system; see the [scope note](README.md).

- **Origin:** *Existing* gaps were there before the LIR service was added.
  *Extended* ones also existed, and now apply to one more component. *New* ones
  came with this change.
- **Proposed fix** is a proposal until an owner and a milestone are set.
- "Step 2" is the release that sends users to `lir` and `wren` (chart 0.6.0).

## Open entries

| ID | Controls | Gap | Origin | Proposed fix | Owner | Milestone |
|---|---|---|---|---|---|---|
| LIR-01 | AC-6, AU-9 | The restricted database roles for `lir` and `lir-worker` are optional. By default both use the owner's login | New | Require the restricted login outside development | TBD | TBD |
| LIR-02 | AC-6, IA-5 | The role `dcim_lir` can read more account data than the service needs, and `dcim_lir_worker` more settings | New | Read only the needed columns and settings, and narrow the grants | TBD | TBD |
| LIR-03 | SC-7, AC-4 | The chart's default network policy is broad. `lir`, `lir-worker` and `wren` have narrower ones for incoming traffic: `lir` admits `wren`, `finch` and the configured ingress controller, `wren` admits `finch` and that controller. `finch` has only the default policy, which admits every namespace, and passes LIR calls on. So any pod in the cluster can reach the API of `lir` through `finch`, and `lir.allowFrom` does not limit that. `lir` still authenticates and authorizes every call, and the same API in `otter-go` could be reached in this way before. `lir` and `lir-worker` can still reach the whole cluster. The policies of `lir` and `wren` were tried once by hand on a cluster, before chart 0.7.0 let `finch` reach `lir` and without a real ingress controller. Those of 0.7.0 were tried by hand on single-node k3s with Traefik: `lir` and `wren` refused a pod of another namespace, and `lir` answered through `finch`. No automated test covers them | Existing | Policies per component, including `finch`; test them on a cluster in CI | TBD | TBD |
| LIR-04 | SC-12, IA-5 | Session tokens are signed with a symmetric key, so each service that checks them holds a key that can also sign them. `lir` is one more such service | Extended | Sign with a private key that only `otter-go` holds | TBD | TBD |
| LIR-05 | SC-23, AC-2 | The caches for used console assertions and for account status are per process. Reuse is detected only within one process, and disabling an account can take 15 seconds to apply to console sign-ins | Extended | Shared store for used assertions; clear cached accounts when they are disabled | TBD | TBD |
| LIR-06 | SC-8, SC-13 | TLS is not required between pods or to PostgreSQL, and the images do not use a FIPS-validated cryptographic module | Extended | State what the cluster network encrypts; require verified TLS to PostgreSQL; build all images with a validated module | TBD | TBD |
| LIR-07 | SR-3, SR-4, SA-10, SA-11, CM-2 | Images are not signed or scanned and have no SBOM. The Go images use base images by tag, `wren` one from outside Iron Bank. `wren` can be published although cargo-deny or the end-to-end tests fail | Extended | Sign, scan and add SBOMs; pin base images by digest; approve or replace the `wren` base; make the checks required before merging | TBD | TBD |
| LIR-08 | AU-3, AC-7 | The source address in audit rows and sign-in limits is the one the nearest proxy reports. Callers that reach the service without passing a proxy are trusted to name it, and behind several proxies it is right only if they are configured | Existing; closed for clients behind a single proxy | Set `global.config.trustedProxies` for each installation; limit who can reach `otter-go` directly | TBD | TBD |
| LIR-09 | AU-5, AU-12 | An audit row is written after the change, as a separate statement. If that fails, only a log line remains | Existing; reduced: submitting a NIC form and its row are one transaction | Write the change and its audit row in one transaction | TBD | TBD |
| LIR-10 | AU-2, AU-12 | Not audited: requests refused for a missing right, because a right is limited, or because the object is outside the caller's scope; ARIN registrations and removals; changes to the ARIN settings | Existing | Audit refusals with a rate limit; audit the worker's actions before it is enabled | TBD | Before the worker is enabled |
| LIR-11 | AU-3 | Audit rows of LIR and NIC forms lack the source address and request id. No row names the service that wrote it or the console tool used. Rows for changed organizations, sites and ASNs do not name the changed fields, except the name and ARIN handle of an organization and the organization of a site | Existing; matters more with two services | Fill these fields in `audit.Record` | TBD | TBD |
| LIR-12 | IA-5, SC-12, CM-6 | The chart and services do not check that secrets were set for the installation | Existing; the chart now refuses an empty session key for `lir` | Refuse to render or start without installation-specific secrets | TBD | TBD |
| LIR-13 | SC-28, IA-5, SC-8 | DCIM does not encrypt the ARIN credential before storing it, and accepts an ARIN address without TLS | Existing | Encrypt it, as is done for DNSSEC private keys; refuse addresses without TLS | TBD | Before the worker is enabled |
| LIR-15 | SC-18, AC-4 | The embedded page of `wren` relies on the console gateway for its framing policy | New | Verify the gateway's policy; keep the page closed to others, as the chart does | TBD | Before embedded use |
| LIR-18 | AU-10 | Embedded in the console, `wren` asks who is signed in before every change. A change of user between that answer and the change itself is not noticed. Tested against a stub console only | New; reduced | Let the client name the expected user and the API compare; test with the real console | TBD | Before embedded use |
| LIR-19 | SI-10 | Choosing a free block and saving it are not one step, so approvals at the same time can overlap | Existing | Lock per pool, or a database constraint against overlaps | TBD | Before the worker is enabled |
| LIR-20 | IA-5 | `otter-go` and other existing components get the database login in the pod definition. `lir` and `lir-worker` read it from a Secret | Existing | Move it to a Secret everywhere | TBD | TBD |
| LIR-21 | SI-11, SC-5 | Error texts for single rows of an address, subnet or DNS zone import can contain database details. `heron` has no request size limit, and `otter-go` does not limit how many large uploads run at the same time | Existing; reduced: asset imports give fixed texts | Use the fixed texts for the other imports; add the limits | TBD | TBD |
| LIR-22 | AC-3 | ASNs are not checked against the caller's organizations. Lists of ASNs, role mappings and role assignments can show IDs or names of other organizations, but no contacts | Existing; reduced: setting or changing the organization of a site needs an unlimited grant. Clearing an ASN owner that the caller cannot see is refused, but replacing it or deleting the ASN is not | Check the organization when an ASN is set, changed or deleted; filter the lists | TBD | TBD |
| LIR-23 | AC-3, AC-5, AC-6 | Older direct role assignments can have lost their limit. Such a role counts as unlimited, and unlimited holders decide on the requests of every organization. Nothing in the database shows which assignments are affected | Existing; reduced: a role and its limits are now saved together, new limits need a valid target, and a limit without a target matches nothing | Review all unlimited assignments: the Admin page [marks them](../DEPLOYMENT.md#upgrading-role-assignments-need-a-valid-target), and DEPLOYMENT.md has a [query for unlimited administrators](../DEPLOYMENT.md#before-make-sure-an-administrator-remains) | TBD | TBD |
| LIR-24 | PT-2, PT-3, RA-8, AC-3(14) | Organizations hold names, email addresses and phone numbers of contacts. Whoever may see an organization sees all of them, and reading them is not audited. Purpose, authority and retention are not documented | Existing; reduced: limited users see only their organizations | Privacy assessment by the system owner; then decide whether to show contacts only with `inventory:organizations:read` | TBD | TBD |
| LIR-25 | SI-10 | Updating an organization accepts values of the wrong type and empty required fields, and stores them as empty | Existing | Validate as on create | TBD | Before the worker is enabled |
| LIR-26 | AC-3 | For each request, the capabilities of a user's directly assigned roles and their limits are read in two steps. A change to the user's roles at that moment can be applied only in part | Existing | Read both in one step | TBD | TBD |
| LIR-27 | AC-3 | Whoever may change all LIR pools can add a supernet by its ID from a fabric that they cannot read in IPAM, and then sees its prefix, name, description and site | Existing | Decide whether pool administration covers all fabrics; if not, check the fabric when a block is added | TBD | TBD |
| POAM-028 | IA-2(12) | The production `acr` value for CAC/PIV sign-in through the console is not settled | Existing | Set and test the production value | TBD | TBD |
| POAM-029 | AU-3, AU-12 | `otter-go`: the audit row of an asset import does not name the assets, or why rows were refused, and has no `site_id`, so auditors limited to sites do not see it. Rows for changed assets name only a changed rack | Existing; reduced: import rows hold counts and sites, and rows for deleted cables name both ends | Write one row for each changed asset with its site; name all changed fields | TBD | TBD |
| POAM-030 | SI-10 | `otter-go`: creating or changing a single asset with an unknown value for a field such as `kind` or `face` gives a server error instead of the allowed values. No database text is returned | Existing; reduced: asset imports check these values | Use the check of the import for single assets too | TBD | TBD |
| POAM-031 | AC-5 | Nobody can approve a LIR request or NIC form that they made, but some cases are not covered. Whoever asked to return a block can also confirm the return. One person with two accounts is not detected; a second account can arise at the first SSO or console sign-in. Who submitted a NIC form is kept only in the audit log | Existing; reduced: only a grant without a limit decides, the account that made a request or form cannot approve it, and a NIC form whose submitter is not known cannot be approved | Apply the rule to return confirmation; store the submitter in the form; [review accounts for duplicates](../DEPLOYMENT.md#before-find-people-with-two-accounts) | TBD | TBD |
| POAM-032 | AC-3 | The organization of a site named in a LIR request is not compared with the organization of the request | Existing; reduced: a limited user can name only sites in their scope | Compare the two | TBD | TBD |
| POAM-033 | AC-6, IA-5 | Older API tokens can have a `scope_json`, which is not applied. Such a token has the limits of its owner and no others | Existing; reduced: a new token with one is refused | Replace these tokens; [DEPLOYMENT.md](../DEPLOYMENT.md#before-find-api-tokens-with-a-scope_json) has a query that lists them | TBD | TBD |
| POAM-034 | AC-3 | Role mappings can name a site by its code, which is unique only within a region. New sites can therefore affect existing mappings | Existing; reduced: limited users create sites only in regions in their scope | Store the ID of the target in the mapping. Until then, use IDs as targets | TBD | TBD |
| POAM-035 | AC-3, SI-10 | Changing a fabric through the API fails with an error. Role mappings can name a fabric by its slug, and the API has no separate check for changing the slug | Existing | Repair the change and, in the same step, require an unlimited grant for a new slug, as for the name of an organization | TBD | TBD |

## Closed entries

| ID | Controls | Gap | Closed by | Evidence |
|---|---|---|---|---|
| LIR-14 | AC-3 | LIR pool changes and the organization list were not limited by organization | Chart 0.6.1 | `TestPoolScope_Live`, `TestOrganizationScope_Live`, `TestResponses`. What is left: LIR-22, LIR-24 |

## Notes in the code

| Location | Entry |
|---|---|
| [`internal/auth/console.go`](../../packages/otter-go/internal/auth/console.go), `replayCache` | LIR-05 |
| [`internal/auth/console.go`](../../packages/otter-go/internal/auth/console.go), `userCache` | LIR-05 |
| [`internal/auth/console.go`](../../packages/otter-go/internal/auth/console.go), `authenticate` | POAM-028 |
| [`internal/bgp/mutations.go`](../../packages/otter-go/internal/bgp/mutations.go), `updateAsn` | LIR-22 |
| [`internal/nicreg/registrations.go`](../../packages/otter-go/internal/nicreg/registrations.go), `refuseOwn` | POAM-031 |
| [`internal/clientip/clientip.go`](../../packages/otter-go/internal/clientip/clientip.go) | LIR-08 |
| [`internal/lir/arin/redact.go`](../../packages/otter-go/internal/lir/arin/redact.go) | LIR-13 |
