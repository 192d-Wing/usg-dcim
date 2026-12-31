# Audit logging

Scope: the `audit_log` table, the events of LIR, NIC forms, organizations and sign-in, and
[four inventory and alert events](#inventory-and-alert-events). Other parts of DCIM write
to the same table; their events are not listed here yet. See the [scope note](README.md).

## How a row is written

- `audit.Record` ([record.go](../../packages/otter-go/internal/audit/record.go))
  writes one row after a change has succeeded. `otter-go` and `lir` use the same
  code and write to the same table.
- The row is a separate statement after the change. If it fails, the change stands
  and the service logs `audit_write_failed` with the action and target
  ([LIR-09](POAM.md#open-entries)).
- `nicreg.submit` is the exception: the submission and its row are one transaction. If the
  row cannot be written, the form stays a draft (`TestSubmitForm_NeedsAuditRow_Live`).
- Sign-in events are written by `internal/auth`.

## Record fields

| Column | Content |
|---|---|
| `occurred_at` | Database time |
| `actor_user_id` | The user. For an API token, the token's owner |
| `actor_label` | `user:<id>`, `token:<id>` or `anonymous` |
| `actor_token_id` | Not filled; the token's id is in `actor_label` |
| `actor_ip` | Filled for failed sign-ins and for console sign-in events only. The address the nearest proxy reported, or, with `global.config.trustedProxies` set, the first one before the listed proxies ([LIR-08](POAM.md#open-entries)). In the console this is the gateway's address, not the user's |
| `action` | Event name, see below |
| `target_type`, `target_id` | The object changed |
| `site_id` | The site, if the event has one. LIR and NIC form events have none |
| `request_id` | Not filled for LIR and NIC form events |
| `success` | False for refused sign-ins, and for an asset import in which rows failed and none was saved |
| `diff_json` | Changed fields, on some updates; for LIR, those of pools; for assets, the rack only |
| `metadata_json` | Extra details. For requests signed in through usg-ops-console also `console_sid` and `console_jti`, which match the console gateway's own records |

A row does not say which service wrote it, or for which console tool the user was
signed in ([LIR-11](POAM.md#open-entries)).

Example, an approval through `POST /api/v1/lir/requests/{id}/approve`, with made-up
ids:

```json
{
  "action": "lir.request.approve",
  "actor_user_id": "6f1c0000-0000-4000-8000-000000000001",
  "actor_label": "user:6f1c0000-0000-4000-8000-000000000001",
  "target_type": "lir_request",
  "target_id": "6f1c0000-0000-4000-8000-000000000002",
  "success": true,
  "diff_json": {},
  "metadata_json": {
    "allocation_id": "6f1c0000-0000-4000-8000-000000000003",
    "tenant_supernet_id": "6f1c0000-0000-4000-8000-000000000004",
    "approved_pool_id": "6f1c0000-0000-4000-8000-000000000005",
    "prefix": "10.20.0.0/28",
    "arin_initial": "pending"
  }
}
```

## LIR events

`TestRestrictedRole_Live` performs all twelve `lir.*` actions through the `lir`
router and checks that each leaves a row with an actor.

| Action | Target | Extra details |
|---|---|---|
| `lir.pool.create` | `lir_pool` | |
| `lir.pool.update` | `lir_pool` | Changed fields in `diff_json` |
| `lir.pool.delete` | `lir_pool` | `name` and `slug` of the pool, and `detached_supernet_ids`, the source blocks it had. Empty if it had none |
| `lir.pool.attach_supernet`, `lir.pool.detach_supernet` | `lir_pool` | `supernet_id` |
| `lir.request.submit` | `lir_request` | `organization_id` |
| `lir.request.cancel` | `lir_request` | |
| `lir.request.approve` | `lir_request` | See the example |
| `lir.request.reject` | `lir_request` | `reason` |
| `lir.allocation.return-request` | `lir_allocation` | `reason` |
| `lir.allocation.return-confirm` | `lir_allocation` | `prior_arin_status`, `new_arin_status`, `tenant_supernet_id`, `tenant_supernet`, `prefix`, `organization_id` (the former holder), and `notes`, if sent. See [below](#confirmed-returns) |
| `lir.allocation.arin.retry` | `lir_allocation` | |
| `ipam.supernet.move` (written by `otter-go`) | `supernet` | `prefix`, source and target fabric and VRF, `owner_organization` |

A refused pool delete changes nothing and leaves no row (`TestPoolDelete_Live`).

### Confirmed returns

Confirming a return also deletes the tenant's supernet. There is no separate
`supernet.delete` row for that: search for `lir.allocation.return-confirm` with the
`tenant_supernet_id`. `tenant_supernet` says what happened to it:

| Value | Meaning |
|---|---|
| `deleted from IPAM` | The return deleted it |
| `was already gone from IPAM` | It did not exist before the return |
| `still in IPAM` | It was not deleted, because the database schema is older than migration 00072 |
| `not known` | The return is done, but the check afterwards failed. The cause is in the service log |

- The row does not name the fabric, VRF, site or name of the deleted supernet. If it was
  moved, the row of `ipam.supernet.move` has the fabric and VRF.
- A refused confirm changes nothing and leaves no row. If the database refused it, for
  example because the block is in use, the service logs `request_failed`.
- The row is written after the return, so it can be lost
  ([LIR-09](POAM.md#open-entries)).
- When someone deletes a block that was returned before migration 00072, `otter-go` writes
  `supernet.delete` with the supernet as target and no details.

Tests: `TestReturnConfirm_AuditNamesTheBlock` (fields and all four values),
`TestReturnReleasesBlock_Live`, `TestReturnMigrationDown_Live`,
`TestReturnConfirm_Refused` (no row, one log line) and `TestReturnedBeforeFix_Live`
(deletion by hand).

## NIC form events

`otter-go` writes these, with the target type `nic_registration`:

| Action | When | Extra details |
|---|---|---|
| `nicreg.create` | A form is saved as a draft or submitted at once | `template_type`, `organization_id`, `status` |
| `nicreg.submit` | A draft is submitted. Approval reads this row to refuse the submitter. Without it, approval of the form gives 409 ([POAM-031](POAM.md#open-entries)) | |
| `nicreg.cancel` | A form is cancelled | |
| `nicreg.approve` | A form is approved | `push_to_arin`, empty if not chosen |
| `nicreg.reject` | A form is rejected | |

Notes on a decision or cancellation are not in the row. `TestDecisionScope_Live` checks
that each approval and rejection writes one row with the actor, and `push_to_arin` for an
approval. `TestSubmitForm_NeedsAuditRow_Live` checks the row of a submission. No test
checks the rows of `nicreg.create` and `nicreg.cancel`.

## Organization events

`otter-go` writes `organization.create`, `organization.update` and
`organization.delete`, with the organization as target. Rows for updates show
the old and new name and ARIN handle if they changed, and `site.update` the old and new
organization of a site. Other changed fields are not named
([LIR-11](POAM.md#open-entries)). Tests check that each change writes one row
(`TestUpdate_OwnOrganization`, `TestCreateDelete_NeedUnlimited`) and the old and new values
(`TestUpdate_AuditsIdentity`, `TestUpdate_AuditsOwner`, `TestOwnerFields_Live`).

## Inventory and alert events

`otter-go` writes these. The list is not complete: other inventory and alert changes are
recorded too, but not described here yet.

| Action | Target | `site_id` | Extra details |
|---|---|---|---|
| `alert.ack` | `alert` | Site of the alert, if it has one | `note`, if one was sent. The alert itself does not keep the note |
| `cable.delete` | `cable` | Site of the cable | `a_asset_id`, `a_port`, `b_asset_id`, `b_port`, `label` |
| `asset.update` | `asset` | Site of the asset | `rack_id` with `from` and `to` in `diff_json`, if the rack changed. Other changed fields are not named |
| `asset.bulk_upsert` | `asset`, without an ID | None | One row for each import: `inserted`, `updated`, `failed`, `site_ids` (at most 100) and `site_count` (all) |

- `site_ids` holds the sites named in the rows, and those of existing assets that the
  rows matched, also when a row was refused. The row does not name the assets or the
  reasons.
- Users limited to certain sites do not see the import rows, because these have no
  `site_id`.
- Tests: `TestInventoryAuditDetail_Live` (details of the first three),
  `TestSiteScopeAllowed_Live` (site of `alert.ack` and `cable.delete`),
  `TestBulkAssetScope_Live` and `TestBulkAssets_AuditRow` (imports).

## Sign-in events

| Action | When | Written by |
|---|---|---|
| `auth.login`, `auth.oidc_login` | Sign-in, successful or refused | `otter-go` |
| `auth.refresh`, `auth.logout` | Session refresh and sign-out | `otter-go` |
| `auth.console_reject` | A console assertion was refused, or its account is disabled | `otter-go`, `lir` |
| `auth.console_jit_create` | First console sign-in created an account | `otter-go`, `lir` |

- Refused sign-ins carry a `reason`. A LIR assertion used on an `otter-go` call it
  is not allowed on has the reason `audience_not_allowed_here`.
- Rows for refused sign-ins are limited per source and in total. Those left out are
  counted in `suppressed` on the next row
  (`TestDispatch_AuditsFailuresBoundedWithoutTokenData`,
  `TestLogin_FailureAuditIsBounded`).

## Not recorded

- Requests refused for a missing capability or scope, and refused session tokens
  ([LIR-10](POAM.md#open-entries)).
- Reading organizations and their contacts ([LIR-24](POAM.md#open-entries)).
- Networks the ARIN worker registers or removes, which appear in its log only, and
  changes made directly in the database, such as the `arin.regrws.*` settings
  ([LIR-10](POAM.md#open-entries)).

## Protection and access

- Triggers from migration `00050` reject `UPDATE` and `DELETE` on `audit_log`. They
  do not bind the table's owner or cover `TRUNCATE`; see
  [DEPLOYMENT.md](../DEPLOYMENT.md#audit-log-immutability--worm-export). No
  automated test covers the triggers.
- The optional database role `dcim_lir` can add audit rows, but not read, change or
  delete them (`TestRestrictedRole_RefusesTheRest_Live`). By default `lir` uses the
  owner's login instead ([LIR-01](POAM.md#open-entries)).
- `GET /api/v1/audit/log` needs `audit:events:read`. Users limited to certain sites
  see only rows of those sites, so they see no LIR or NIC form events.

## Retention and export

No job deletes audit rows, and there is no retention setting. DCIM has no built-in
export to a SIEM or write-once store; operators must set one up.
