# Plan of action and milestones

Open gaps in the LIR service, its ARIN worker and web app, and the shared mechanisms
they use. This is not a list for the whole system; see the
[scope note](README.md).

- **Origin:** *Existing* gaps were there before the LIR service was added.
  *Extended* ones also existed, and now apply to one more component. *New* ones
  came with this change.
- **Proposed fix** is a proposal until an owner and a milestone are set.
- "Step 2" is the planned release that sends users to `lir` and `wren`.

## Open entries

| ID | Controls | Gap | Origin | Proposed fix | Owner | Milestone |
|---|---|---|---|---|---|---|
| LIR-01 | AC-6, AU-9 | The restricted database roles for `lir` and `lir-worker` are optional. By default both use the owner's login | New | Require the restricted login outside development | TBD | TBD |
| LIR-02 | AC-6, IA-5 | The role `dcim_lir` can read more account data than the service needs, and `dcim_lir_worker` more settings | New | Read only the needed columns and settings, and narrow the grants | TBD | TBD |
| LIR-03 | SC-7, AC-4 | The chart's default network policy is broad. `lir`, `lir-worker` and `wren` have narrower ones for incoming traffic, but `lir` and `lir-worker` can still reach the whole cluster. No policy was tested on a cluster | Existing; incoming traffic to the new components is closed | Policies per component; test them on a cluster | TBD | TBD |
| LIR-04 | SC-12, IA-5 | Session tokens are signed with a symmetric key, so each service that checks them holds a key that can also sign them. `lir` is one more such service | Extended | Sign with a private key that only `otter-go` holds | TBD | TBD |
| LIR-05 | SC-23, AC-2 | The caches for used console assertions and for account status are per process. Reuse is detected only within one process, and disabling an account can take 15 seconds to apply to console sign-ins | Extended | Shared store for used assertions; clear cached accounts when they are disabled | TBD | TBD |
| LIR-06 | SC-8, SC-13 | TLS is not required between pods or to PostgreSQL, and the images do not use a FIPS-validated cryptographic module | Extended | State what the cluster network encrypts; require verified TLS to PostgreSQL; build all images with a validated module | TBD | TBD |
| LIR-07 | SR-3, SR-4, SA-10, SA-11, CM-2 | Images are not signed or scanned and have no SBOM. The Go images use base images by tag, `wren` one from outside Iron Bank. `wren` can be published although its unit tests, browser tests or cargo-deny fail | Extended | Sign, scan and add SBOMs; pin base images by digest; approve or replace the `wren` base; make the checks required before merging | TBD | TBD |
| LIR-08 | AU-3, AC-7 | The source address in audit rows and sign-in limits is not checked against a list of trusted proxies | Existing | Configure the trusted proxies, in `otter-go` and `lir` together | TBD | Before step 2 |
| LIR-09 | AU-5, AU-12 | An audit row is written after the change, as a separate statement. If that fails, only a log line remains | Existing | Write the change and its audit row in one transaction | TBD | TBD |
| LIR-10 | AU-2, AU-12 | Not audited: requests refused for a missing right, ARIN registrations and removals, changes to the ARIN settings | Existing | Audit refusals with a rate limit; audit the worker's actions before it is enabled | TBD | Before the worker is enabled |
| LIR-11 | AU-3 | LIR audit rows lack the source address and request id. No row names the service that wrote it or the console tool used | Existing; matters more with two services | Fill these fields in `audit.Record` | TBD | TBD |
| LIR-12 | IA-5, SC-12, CM-6 | The chart and services do not check that secrets were set for the installation | Existing; the chart now refuses an empty session key for `lir` | Refuse to render or start without installation-specific secrets | TBD | TBD |
| LIR-13 | SC-28, IA-5 | DCIM does not encrypt the ARIN credential before storing it | Existing | Encrypt it, as is done for DNSSEC private keys | TBD | Before the worker is enabled |
| LIR-14 | AC-3, SI-10, SI-11, SC-5 | LIR pool changes and the organization list are not limited by organization. Some over-long input gives a general error, some conflict answers contain database details, and `otter-go` has no request size limit | Existing; the size limit is closed for `lir` | Fix in `otter-go` and `lir` together | TBD | Before step 2 |
| LIR-15 | SC-18, AC-4 | The embedded page of `wren` relies on the console gateway for its framing policy | New | Verify the gateway's policy; keep the page closed to others, as the chart does | TBD | Before embedded use |
| LIR-17 | AC-3 | A scope set on an identity provider role mapping is stored but not applied. Scopes on roles assigned directly to a user are | Existing | Apply it, or refuse to store it | TBD | Before step 2 |
| LIR-18 | AU-10, AC-3 | Embedded in the console, `wren` does not notice when another user signs in, so the page and the audit record can refer to different people. The API applies the current user's rights | New | Check the user again when the page regains focus and after a session refresh | TBD | Before embedded use |
| LIR-19 | SI-10 | Choosing a free block and saving it are not one step, so approvals at the same time can overlap | Existing | Lock per pool, or a database constraint against overlaps | TBD | Before the worker is enabled |
| LIR-20 | IA-5 | `otter-go` and other existing components get the database login in the pod definition. `lir` and `lir-worker` read it from a Secret | Existing | Move it to a Secret everywhere | TBD | TBD |
| POAM-028 | IA-2(12) | The production `acr` value for CAC/PIV sign-in through the console is not settled | Existing | Set and test the production value | TBD | TBD |

## Notes in the code

| Location | Entry |
|---|---|
| [`internal/auth/console.go`](../../packages/otter-go/internal/auth/console.go), `replayCache` | LIR-05 |
| [`internal/auth/console.go`](../../packages/otter-go/internal/auth/console.go), `userCache` | LIR-05 |
| [`internal/auth/console.go`](../../packages/otter-go/internal/auth/console.go), `authenticate` | POAM-028 |
