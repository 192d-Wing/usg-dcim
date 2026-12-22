# SSO roles, capabilities and menus

How an SSO login turns into DCIM permissions, and what to check when a user
signs in but menus are missing. To try SSO locally, see "SSO smoke (Keycloak)"
in [DEPLOYMENT.md](../DEPLOYMENT.md).

## From login to menus

1. The identity provider returns an **ID token**. otter-go reads role names
   from its `realm_access.roles`, `resource_access.<client>.roles`, `groups`
   and `roles` claims (`extractIdpRoles` in
   [oidc.go](../../packages/otter-go/internal/auth/oidc.go)).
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
migration runs. The migrations do not create that role, so on a new
database no mapping is added: both the role and the mapping have to be created
separately. Other roles always need their own mapping.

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
3. After a change in Keycloak, sign out and back in.

This does not apply when finch is embedded in usg-ops-console, which handles
sign-in itself and stores no token in the browser.
