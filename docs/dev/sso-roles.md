# SSO roles, capabilities and menus

How an SSO login turns into DCIM permissions, and what to check when a user
signs in but menus are missing. To try SSO locally, see "SSO smoke (Keycloak)"
in [DEPLOYMENT.md](../DEPLOYMENT.md).

## From login to menus

1. The identity provider returns an **ID token**. otter-go reads role names
   from its `realm_access.roles`, `roles` and
   `resource_access.<DCIM client>.roles` claims (`extractIdpRoles` in
   [oidc.go](../../packages/otter-go/internal/auth/oidc.go)). Roles of other
   clients are ignored. `groups` count only when `DCIM_OIDC_GROUPS_AS_ROLES`
   (Helm: `global.config.oidc.groupsAsRoles`) is on.
2. otter-go issues its own session token with those names in `idp_roles`.
3. On each request, otter-go looks up `idp_roles` in `oidc_role_mappings` to
   find the DCIM roles and their capabilities, then adds the capabilities from
   roles assigned directly to the user (`resolveCaps` in
   [middleware.go](../../packages/otter-go/internal/auth/middleware.go)).
4. `GET /api/v1/auth/me` returns the resulting `capabilities`. finch hides menu
   items whose capability is missing (`NAV_ITEMS` in
   [cloudscape-shell.tsx](../../packages/finch/src/components/layout/cloudscape-shell.tsx)).

Hiding a menu is only a display choice; the API enforces capabilities itself.

Role names from the identity provider are fixed in the session token until it
is refreshed or the user signs in again. Changes to DCIM roles or mappings
apply from the next request, but finch may show old menus until it is reloaded
or the user signs in again.

## Keycloak: put roles in the ID token

Roles must be in the ID token, not only the access token. If they are missing
there, sign-in works but `idp_roles` is empty, so an SSO-only user sees just
the menus that need no capability, such as Sites and Racks.

Give the DCIM client a realm-role mapper with these settings:

```text
protocolMapper:     oidc-usermodel-realm-role-mapper
claim.name:         realm_access.roles
multivalued:        true
id.token.claim:     true
access.token.claim: true
```

[keycloak-realm.json](../../deploy/docker/keycloak-realm.json) has a working
example.

## Role mappings

Migration `00043` maps the identity provider role `dcim-admin` to the DCIM role
`EnterpriseAdmin`, but only if `EnterpriseAdmin` already exists when the
migration runs. The migrations do not create that role, so on a new database no
mapping is added. Create both with the `bootstrap-admin` command: see
[First administrator](../DEPLOYMENT.md#first-administrator). Add mappings for
other roles on the Admin page.

### Limiting a mapping

A mapping can carry a scope: one dimension and one target. The target is a name
or code from the table, or the item's ID.

| Dimension | Target | Reaches |
| --- | --- | --- |
| `region` | region code | the region and its sites |
| `site` | site code | the site |
| `site_group` | site group name | the group's sites |
| `organization` | organization name | the organization, its sites, and its LIR and NIC records |
| `fabric` | fabric slug | the fabric's IPAM and DNS data |
| `enclave`, `classification` | the label itself | only the label checks when sites and fabrics are created or changed; no site or fabric lists |

- A mapping without a scope is unlimited.
- Mapped roles add up, with each other and with directly assigned roles. For two
  regions, map two identity provider roles.
- Directly assigned roles do not always add up. On most routes, a role that names
  exactly the needed capability hides the user's wider direct roles, and a role with
  `*` hides those with other wildcards. So someone with an unlimited `*` and
  `inventory:sites:read` limited to one site sees only that site.
- A limited role is no way to take rights away. It hides nothing that comes from a
  mapped role, and where a capability is needed without a scope, one unlimited role is
  enough (see [below](#who-can-change-users-roles-and-mappings)). To restrict someone,
  remove the wider role.
- Matching is exact and case-sensitive. A target that names nothing, or more than
  one item, is refused when the mapping is saved. Site codes can repeat in
  different regions; use the site's ID for those.
- Targets are looked up on every request. If the item is renamed or deleted, the
  mapping reaches nothing until it is corrected.
- API tokens never use mappings, only roles assigned directly to their owner.

Older versions stored the scope but did not apply it: see
[Upgrading](../DEPLOYMENT.md#upgrading-scoped-role-mappings-now-apply).

## Who can change users, roles and mappings

Users, roles, assignments, role mappings and system settings belong to no site or
organization, so a scope can't limit changes to them.

- Changing them needs the `admin:…` capability **without a scope**. With a scope,
  the same capability only allows viewing, and what it shows is not filtered.
- Nobody can pass on more than they hold. Assigning or mapping a role, or changing
  its capabilities, needs every capability in the role without a scope, even if the
  assignment or mapping has one.
- Setting a password counts as granting everything the user's assigned roles allow.
- One unlimited role is enough, even if the same person also has limited ones.
- The same rule holds for creating, renaming or deleting organizations, for changing
  LIR pools, and for deciding on LIR requests, returns and NIC forms; see
  [lir.md](../lir.md#organizations).
- API tokens have their owner's scope. Anyone with `admin:api-tokens:…` can manage
  their own; revoking someone else's needs `admin:api-tokens:delete` without a scope.

These rules came with
[an upgrade that affects limited administrators](../DEPLOYMENT.md#upgrading-limited-administrators-can-no-longer-change-admin-records).

## Which account an SSO login uses

DCIM finds the account by the identity provider's `sub`. If none matches, it
looks for an account with the same email, and links it only if all of these hold:

- the ID token has `email_verified: true`;
- the account has no local password; and
- the account is not linked to another identity.

If the email is in use but a condition fails, sign-in is refused with "this email
belongs to an existing DCIM account". With no matching account, a new one is
created, with only the rights its roles map to.

`sub` values change if the Keycloak realm is recreated or replaced, so every
existing user is then refused. After confirming who owns an account, someone with
database access can clear its old link and password. The next sign-in with that
verified email links it again:

```sql
UPDATE users SET sso_subject = NULL, password_hash = NULL WHERE email = 'user@example.mil';
```

A disabled user cannot sign in, and their open sessions stop working on the next
request.

## Local login

- **Limits:** one address gets 10 attempts at an account in 15 minutes, and an
  account gets 50 from all addresses together. More are refused, even with the
  right password. Successful sign-ins from an address clear its own count. Each
  API replica counts separately, and a restart clears the counts. Someone who
  keeps guessing can therefore block local login to that account; SSO and open
  sessions still work.
- **Audit:** failed and refused sign-ins are recorded as `auth.login` or
  `auth.oidc_login` with a reason and source address. Floods are summarised in a
  `suppressed` count.
- **Turning it off:** set `DCIM_LOCAL_LOGIN_DISABLED=true` (Helm:
  `global.config.localLoginDisabled`). Check that an administrator can sign in
  with SSO first.

## Troubleshooting missing menus

1. In the browser's network tab, check `capabilities` in the
   `/api/v1/auth/me` response. If the expected ones are there, reload finch.
2. If not, decode the session token in the browser console:

   ```js
   JSON.parse(atob(localStorage.getItem('dcim.token').split('.')[1].replace(/-/g, '+').replace(/_/g, '/')))
   ```

   - `idp_roles` missing: fix the Keycloak mapper above, or give the user the
     role in Keycloak.
   - `idp_roles` present: check that a mapping exists for that exact name
     (case matters) and that its DCIM role has the capability.
   - menus present but lists empty, or 403 "outside your scope": check the
     mapping's scope with the query in
     [Upgrading](../DEPLOYMENT.md#upgrading-scoped-role-mappings-now-apply).
   - Admin page visible but changes give 403: see
     [Who can change users, roles and mappings](#who-can-change-users-roles-and-mappings).
3. After a change in Keycloak, sign out and back in.

This does not apply when finch is embedded in usg-ops-console, which handles
sign-in itself and stores no token in the browser.
