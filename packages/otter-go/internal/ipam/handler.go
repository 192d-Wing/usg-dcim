// Package ipam holds GET handlers for IPAM resources: fabrics,
// supernets, vrfs, subnets, addresses, overlays, vnis, vteps,
// vtep-memberships, dhcp/servers. Computed endpoints (utilization,
// free-space) deferred — they're domain logic, not straight SELECTs.
// Writes still served by Python otter until Phase 2.
package ipam

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/audit"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/diff"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/leasesync"
	"github.com/usg-dcim/packages/otter-go/internal/dhcp/push"
	"github.com/usg-dcim/packages/otter-go/internal/httpx"
	"github.com/usg-dcim/packages/otter-go/internal/links"
)

type Querier interface {
	ListVrfs(ctx context.Context, arg dbq.ListVrfsParams) ([]dbq.Vrf, error)
	CountVrfs(ctx context.Context, arg dbq.CountVrfsParams) (int64, error)
	GetVrf(ctx context.Context, id uuid.UUID) (dbq.Vrf, error)
	ListSubnets(ctx context.Context, arg dbq.ListSubnetsParams) ([]dbq.ListSubnetsRow, error)
	CountSubnets(ctx context.Context, arg dbq.CountSubnetsParams) (int64, error)
	GetSubnet(ctx context.Context, id uuid.UUID) (dbq.GetSubnetRow, error)
	ListIPAddresses(ctx context.Context, arg dbq.ListIPAddressesParams) ([]dbq.ListIPAddressesRow, error)
	CountIPAddresses(ctx context.Context, arg dbq.CountIPAddressesParams) (int64, error)
	GetIPAddress(ctx context.Context, id uuid.UUID) (dbq.GetIPAddressRow, error)
	ListAddressStringsInSubnet(ctx context.Context, subnetID uuid.UUID) ([]string, error)
	ListSubnetsForFreeSpace(ctx context.Context, arg dbq.ListSubnetsForFreeSpaceParams) ([]dbq.ListSubnetsForFreeSpaceRow, error)
	ListAddressesInSubnets(ctx context.Context, subnetIDs []uuid.UUID) ([]dbq.ListAddressesInSubnetsRow, error)

	ListFabrics(ctx context.Context, arg dbq.ListFabricsParams) ([]dbq.Fabric, error)
	CountFabrics(ctx context.Context, arg dbq.CountFabricsParams) (int64, error)
	GetFabric(ctx context.Context, id uuid.UUID) (dbq.Fabric, error)
	ListSupernets(ctx context.Context, arg dbq.ListSupernetsParams) ([]dbq.ListSupernetsRow, error)
	CountSupernets(ctx context.Context, arg dbq.CountSupernetsParams) (int64, error)
	GetSupernet(ctx context.Context, id uuid.UUID) (dbq.GetSupernetRow, error)
	ListSubnetPrefixesBySupernet(ctx context.Context, supernetID uuid.UUID) ([]string, error)
	ListSupernetsForCarver(ctx context.Context, arg dbq.ListSupernetsForCarverParams) ([]dbq.ListSupernetsForCarverRow, error)
	ListSubnetPrefixesBySupernets(ctx context.Context, supernetIDs []uuid.UUID) ([]dbq.ListSubnetPrefixesBySupernetsRow, error)

	ListOverlays(ctx context.Context, arg dbq.ListOverlaysParams) ([]dbq.Overlay, error)
	CountOverlays(ctx context.Context, arg dbq.CountOverlaysParams) (int64, error)
	ListVnis(ctx context.Context, arg dbq.ListVnisParams) ([]dbq.VNI, error)
	CountVnis(ctx context.Context, arg dbq.CountVnisParams) (int64, error)
	ListVteps(ctx context.Context, arg dbq.ListVtepsParams) ([]dbq.ListVtepsRow, error)
	CountVteps(ctx context.Context, arg dbq.CountVtepsParams) (int64, error)
	ListVtepMemberships(ctx context.Context, arg dbq.ListVtepMembershipsParams) ([]dbq.VtepVniMembership, error)
	CountVtepMemberships(ctx context.Context, arg dbq.CountVtepMembershipsParams) (int64, error)
	ListDhcpServers(ctx context.Context, arg dbq.ListDhcpServersParams) ([]dbq.ListDhcpServersRow, error)
	CountDhcpServers(ctx context.Context, arg dbq.CountDhcpServersParams) (int64, error)

	ListVrfBgpPeers(ctx context.Context, arg dbq.ListVrfBgpPeersParams) ([]dbq.ListVrfBgpPeersRow, error)
	CountVrfBgpPeers(ctx context.Context, arg dbq.CountVrfBgpPeersParams) (int64, error)

	// Fabrics
	CreateFabric(ctx context.Context, arg dbq.CreateFabricParams) (dbq.Fabric, error)
	UpdateFabric(ctx context.Context, arg dbq.UpdateFabricParams) (dbq.Fabric, error)
	CountVrfsInFabric(ctx context.Context, fabricID uuid.UUID) (int64, error)
	DeleteFabric(ctx context.Context, id uuid.UUID) error
	// VRFs
	CreateVrf(ctx context.Context, arg dbq.CreateVrfParams) (dbq.Vrf, error)
	UpdateVrf(ctx context.Context, arg dbq.UpdateVrfParams) (dbq.Vrf, error)
	CountSupernetsInVrf(ctx context.Context, vrfID uuid.UUID) (int64, error)
	DeleteVrf(ctx context.Context, id uuid.UUID) error
	// VrfBgpPeers
	CreateVrfBgpPeer(ctx context.Context, arg dbq.CreateVrfBgpPeerParams) (dbq.CreateVrfBgpPeerRow, error)
	UpdateVrfBgpPeer(ctx context.Context, arg dbq.UpdateVrfBgpPeerParams) (dbq.UpdateVrfBgpPeerRow, error)
	DeleteVrfBgpPeer(ctx context.Context, id uuid.UUID) error
	// Supernets
	CreateSupernet(ctx context.Context, arg dbq.CreateSupernetParams) (dbq.CreateSupernetRow, error)
	UpdateSupernet(ctx context.Context, arg dbq.UpdateSupernetParams) (dbq.UpdateSupernetRow, error)
	CountSubnetsInSupernet(ctx context.Context, supernetID uuid.UUID) (int64, error)
	DeleteSupernet(ctx context.Context, id uuid.UUID) error
	GetSupernetVrfAndFabric(ctx context.Context, id uuid.UUID) (dbq.GetSupernetVrfAndFabricRow, error)
	// Move endpoint — relocates a tenant-owned supernet out of the LIR
	// landing fabric. See internal/ipam/move.go.
	GetSupernetForMove(ctx context.Context, id uuid.UUID) (dbq.GetSupernetForMoveRow, error)
	GetVrfForMove(ctx context.Context, id uuid.UUID) (dbq.GetVrfForMoveRow, error)
	MoveSupernet(ctx context.Context, arg dbq.MoveSupernetParams) (dbq.MoveSupernetRow, error)
	// Subnets
	CreateSubnet(ctx context.Context, arg dbq.CreateSubnetParams) (dbq.CreateSubnetRow, error)
	UpdateSubnet(ctx context.Context, arg dbq.UpdateSubnetParams) (dbq.UpdateSubnetRow, error)
	CountAddressesInSubnet(ctx context.Context, subnetID uuid.UUID) (int64, error)
	DeleteSubnet(ctx context.Context, id uuid.UUID) error
	// IPAddresses
	CreateIPAddress(ctx context.Context, arg dbq.CreateIPAddressParams) (dbq.CreateIPAddressRow, error)
	UpdateIPAddress(ctx context.Context, arg dbq.UpdateIPAddressParams) (dbq.UpdateIPAddressRow, error)
	DeleteIPAddress(ctx context.Context, id uuid.UUID) error
	// Overlays
	CreateOverlay(ctx context.Context, arg dbq.CreateOverlayParams) (dbq.Overlay, error)
	UpdateOverlay(ctx context.Context, arg dbq.UpdateOverlayParams) (dbq.Overlay, error)
	CountVnisInOverlay(ctx context.Context, overlayID uuid.UUID) (int64, error)
	DeleteOverlay(ctx context.Context, id uuid.UUID) error
	// VNIs
	CreateVni(ctx context.Context, arg dbq.CreateVniParams) (dbq.VNI, error)
	UpdateVni(ctx context.Context, arg dbq.UpdateVniParams) (dbq.VNI, error)
	DeleteVni(ctx context.Context, id uuid.UUID) error
	// VTEPs
	CreateVtep(ctx context.Context, arg dbq.CreateVtepParams) (dbq.CreateVtepRow, error)
	UpdateVtep(ctx context.Context, arg dbq.UpdateVtepParams) (dbq.UpdateVtepRow, error)
	DeleteVtep(ctx context.Context, id uuid.UUID) error
	// VTEP/VNI memberships
	CreateVtepMembership(ctx context.Context, arg dbq.CreateVtepMembershipParams) (dbq.VtepVniMembership, error)
	DeleteVtepMembership(ctx context.Context, id uuid.UUID) error
	// DHCP servers
	CreateDhcpServer(ctx context.Context, arg dbq.CreateDhcpServerParams) (dbq.CreateDhcpServerRow, error)
	UpdateDhcpServer(ctx context.Context, arg dbq.UpdateDhcpServerParams) (dbq.UpdateDhcpServerRow, error)
	DeleteDhcpServer(ctx context.Context, id uuid.UUID) error
	// DHCP bundle endpoint (PR 3 in the bundle work) — projection of
	// dhcp_servers with base_config + bundle_cache_*; scope + template
	// reads used to live-render when the cache is empty.
	GetDhcpServerBundleRow(ctx context.Context, id uuid.UUID) (dbq.GetDhcpServerBundleRowRow, error)
	ListDhcpScopesForBundle(ctx context.Context, dhcpServerID uuid.UUID) ([]dbq.ListDhcpScopesForBundleRow, error)
	ListDhcpScopeTemplatesByIDs(ctx context.Context, ids []uuid.UUID) ([]dbq.DhcpScopeTemplate, error)

	// ABAC parent-fabric lookups. Used by mutation handlers to resolve
	// {id} → fabric_id before EnforceFabricScope. 1-hop lookups shipped
	// in PR 54; PR 55 adds the 2+ hop transitive lookups for subnet
	// (subnets denormalize fabric_id, so still 1-hop in SQL), address
	// (→subnet→fabric), vni (→overlay→fabric), vtep (→overlay→fabric),
	// and vtep-membership (→vtep→overlay→fabric).
	GetVrfFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetVrfBgpPeerFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetOverlayFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetDhcpServerFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetDhcpScopeFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetSubnetFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetIPAddressFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetVniFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetVtepFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetVtepMembershipFabricID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)

	// Site lookups for linked items (sites, assets, BGP peers). See
	// internal/links.
	links.SiteQ
	GetAssetSiteID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetBgpPeerSiteID(ctx context.Context, id uuid.UUID) (uuid.UUID, error)

	// DHCP push / diff orchestrator queries. The push and diff packages
	// each declare their own narrow Querier interface; embedding them
	// here means *dbq.Queries satisfies ipam.Querier in production and
	// a single test fake covers all DHCP endpoints. Embedding (rather
	// than re-listing each method) keeps the surface in sync as the
	// orchestrators grow. push.BulkQuerier / diff.BulkQuerier embed
	// the per-scope Queriers and add the bulk list queries; embedding
	// the bulk variants here covers both PR 5 (per-scope) and PR 6
	// (bulk) endpoint surfaces.
	push.BulkQuerier
	diff.BulkQuerier
	ListDhcpScopePushHistoryByScope(ctx context.Context, arg dbq.ListDhcpScopePushHistoryByScopeParams) ([]dbq.DhcpScopePushHistory, error)

	// DHCP scope-template CRUD (PR 8). GetDhcpScopeTemplate is
	// distinct from GetDhcpScopeTemplateForPush even though the SELECT
	// shape is identical, so a future shape change on either side
	// doesn't pull the other along (push reads what the renderer
	// needs; CRUD returns the API wire shape).
	ListDhcpScopeTemplates(ctx context.Context, arg dbq.ListDhcpScopeTemplatesParams) ([]dbq.DhcpScopeTemplate, error)
	CountDhcpScopeTemplates(ctx context.Context, arg dbq.CountDhcpScopeTemplatesParams) (int64, error)
	GetDhcpScopeTemplate(ctx context.Context, id uuid.UUID) (dbq.DhcpScopeTemplate, error)
	CreateDhcpScopeTemplate(ctx context.Context, arg dbq.CreateDhcpScopeTemplateParams) (dbq.DhcpScopeTemplate, error)
	UpdateDhcpScopeTemplate(ctx context.Context, arg dbq.UpdateDhcpScopeTemplateParams) (dbq.DhcpScopeTemplate, error)
	DeleteDhcpScopeTemplate(ctx context.Context, id uuid.UUID) error

	// DHCP drift-summary endpoint (PR 9). Three narrow projections
	// the fleet aggregator consumes.
	ListDhcpServersForDriftSummary(ctx context.Context, scopeFabricIds []uuid.UUID) ([]dbq.ListDhcpServersForDriftSummaryRow, error)
	ListDhcpScopeDriftStatusByServers(ctx context.Context, serverIDs []uuid.UUID) ([]dbq.ListDhcpScopeDriftStatusByServersRow, error)
	ListFiringDhcpDriftAlertKeys(ctx context.Context) ([]string, error)

	// DHCP scope read surface (PR 10). LIST per server with filters,
	// GET by id (returns tombstones too — wire shape carries
	// deleted_at).
	ListDhcpScopesByServer(ctx context.Context, arg dbq.ListDhcpScopesByServerParams) ([]dbq.ListDhcpScopesByServerRow, error)
	CountDhcpScopesByServer(ctx context.Context, arg dbq.CountDhcpScopesByServerParams) (int64, error)
	GetDhcpScope(ctx context.Context, id uuid.UUID) (dbq.GetDhcpScopeRow, error)

	// DHCP scope mutation surface (PR 11). CREATE / partial UPDATE /
	// SOFT_DELETE / RESTORE. DELETE also calls push.DeleteScopeFromKea
	// (already in the push.Querier embed above) for best-effort Kea
	// cleanup before tombstoning.
	CreateDhcpScope(ctx context.Context, arg dbq.CreateDhcpScopeParams) (dbq.CreateDhcpScopeRow, error)
	UpdateDhcpScope(ctx context.Context, arg dbq.UpdateDhcpScopeParams) (dbq.UpdateDhcpScopeRow, error)
	SoftDeleteDhcpScope(ctx context.Context, id uuid.UUID) error
	RestoreDhcpScope(ctx context.Context, id uuid.UUID) (dbq.RestoreDhcpScopeRow, error)

	// DHCP reservation ↔ IPAM reconciliation (PR 12). Narrow
	// projection that includes dhcp_duid (PR 94 in Python; not in
	// the standard IPAddress projection). The aggregator in
	// internal/dhcp/reconcile classifies each reservation against
	// these rows.
	ListIPAddressesInSubnetForReconcile(ctx context.Context, subnetID uuid.UUID) ([]dbq.ListIPAddressesInSubnetForReconcileRow, error)

	// DHCP reconcile sync (PR 13). INSERT for unbacked reservations,
	// UPDATE for source=dhcp → source=reservation promotions. The
	// orchestrator in internal/dhcp/reconcile picks which to call
	// per reservation.
	InsertReservationIPAddress(ctx context.Context, arg dbq.InsertReservationIPAddressParams) (uuid.UUID, error)
	PromoteDhcpLeaseToReservation(ctx context.Context, arg dbq.PromoteDhcpLeaseToReservationParams) error

	// DHCP server on-demand sync (PR 17). leasesync.Querier embeds
	// the per-server SyncServer surface; ListEnabledDhcpServers
	// ForLeaseSync resolves the URL server_id to the full row
	// (the orchestrator wants the auth pair, which the standard
	// DhcpServer projection omits).
	leasesync.Querier
	ListEnabledDhcpServersForLeaseSync(ctx context.Context) ([]dbq.ListEnabledDhcpServersForLeaseSyncRow, error)
}

type Handler struct {
	Q     Querier
	Audit audit.Recorder
	// PushKea and DiffKea inject the Kea client builder for the
	// per-scope push and diff endpoints. Production wires
	// push.DefaultKeaClientBuilder / diff.DefaultKeaClientBuilder
	// here; tests substitute fakes so the suite never reaches a
	// live HTTP server. Both are optional — nil falls back to the
	// production default via pushKeaBuilder / diffKeaBuilder in
	// dhcp_push.go.
	PushKea push.KeaClientBuilder
	DiffKea diff.KeaClientBuilder
	// LeaseKea injects the lease-fetch client used by the on-demand
	// POST /dhcp/servers/{id}/sync endpoint (PR 17). nil falls back
	// to leasesync.DefaultKeaClientBuilder via leaseKeaBuilder() in
	// dhcp_server_sync.go.
	LeaseKea leasesync.KeaClientBuilder
}

// scopedListFilter resolves the caller's fabric scope for capCode and
// returns the slice to pass as ScopeFabricIds on a LIST/COUNT params
// struct, plus an ok flag. ok=false means the principal is fabric-
// scoped but holds zero fabric IDs for capCode — caller must
// short-circuit to an empty page without hitting the DB. On ok=true,
// the slice is nil for a global caller (no filter applied in SQL) or a
// non-nil non-empty slice for a fabric-scoped caller.
func scopedListFilter(r *http.Request, capCode string) (ids []uuid.UUID, ok bool) {
	p, _ := auth.From(r.Context())
	ids, scoped := auth.ScopedFabricFilter(p, capCode)
	if scoped && len(ids) == 0 {
		return nil, false
	}
	return ids, true
}

// Read capabilities used by the routes and by the scope checks.
const (
	capVrfsRead      = "ipam:vrfs:read"
	capSubnetsRead   = "ipam:subnets:read"
	capAddressesRead = "ipam:addresses:read"
	capFabricsRead   = "ipam:fabrics:read"
	capSupernetsRead = "ipam:supernets:read"
)

func (h *Handler) Mount(r chi.Router) {
	r.Route("/ipam", func(r chi.Router) {
		r.With(auth.RequireCapability(capVrfsRead)).Get("/vrfs", h.listVrfs)
		r.With(auth.RequireCapability(capVrfsRead)).Get("/vrfs/{id}", h.getVrf)
		r.With(auth.RequireCapability(capSubnetsRead)).Get("/subnets", h.listSubnets)
		r.With(auth.RequireCapability(capSubnetsRead)).Get("/subnets/{id}", h.getSubnet)
		r.With(auth.RequireCapability(capSubnetsRead)).Get("/subnets/{id}/utilization", h.getSubnetUtilization)
		r.With(auth.RequireCapability(capAddressesRead)).Get("/addresses", h.listAddresses)
		r.With(auth.RequireCapability(capAddressesRead)).Get("/addresses/{id}", h.getAddress)
		r.With(auth.RequireCapability(capFabricsRead)).Get("/fabrics", h.listFabrics)
		r.With(auth.RequireCapability(capFabricsRead)).Get("/fabrics/{id}", h.getFabric)
		r.With(auth.RequireCapability(capSupernetsRead)).Get("/supernets", h.listSupernets)
		r.With(auth.RequireCapability(capSupernetsRead)).Get("/supernets/{id}", h.getSupernet)
		r.With(auth.RequireCapability(capSupernetsRead)).Get("/supernets/{id}/utilization", h.getSupernetUtilization)
		r.With(auth.RequireCapability(capSubnetsRead)).Get("/free-space/in-subnets", h.getFreeSpaceInSubnets)
		r.With(auth.RequireCapability(capSupernetsRead)).Get("/free-space/prefixes", h.getFreeSpacePrefixes)
		r.With(auth.RequireCapability("ipam:overlays:read")).Get("/overlays", h.listOverlays)
		r.With(auth.RequireCapability("ipam:vnis:read")).Get("/vnis", h.listVnis)
		r.With(auth.RequireCapability("ipam:vteps:read")).Get("/vteps", h.listVteps)
		r.With(auth.RequireCapability("ipam:vtep-memberships:read")).Get("/vtep-memberships", h.listVtepMemberships)
		r.With(auth.RequireCapability("ipam:dhcp-servers:read")).Get("/dhcp/servers", h.listDhcpServers)
		// Bundle endpoint mirrors Python's get_dhcp_server_bundle at
		// api/ipam.py:1833 — short-circuits on the rerender_dhcp_bundle
		// cache when present, falls back to live render otherwise.
		// Capability is dhcp-servers:bundle, separate from :read so
		// operators can grant the heavy collector-facing endpoint
		// without exposing the rest of the dhcp surface.
		r.With(auth.RequireCapability("ipam:dhcp-servers:bundle")).Get("/dhcp/servers/{id}/bundle", h.getDhcpServerBundle)
		r.With(auth.RequireCapability("ipam:vrf-bgp-peers:read")).Get("/vrf-bgp-peers", h.listVrfBgpPeers)

		// ---- Mutations ----
		// NOTE: PR 42 ports the basic CRUD. CIDR validation, slug
		// regex, supernet-tree containment, per-VRF uniqueness, and
		// fabric's auto-create-default-VRF are deferred to a focused
		// invariants follow-up PR. Simple FK-in-use refusals (delete
		// fabric → vrfs check, delete vrf → supernets, etc.) ARE
		// enforced here as 409s. ABAC fabric-scope enforcement on
		// every mutation that owns or transitively belongs to a fabric
		// landed in PR 54 (1-hop) and PR 55 (2+ hop: subnet, address,
		// vni, vtep, vtep-membership).
		r.With(auth.RequireCapability("ipam:fabrics:create")).Post("/fabrics", h.createFabric)
		r.With(auth.RequireCapability("ipam:fabrics:update")).Patch("/fabrics/{id}", h.updateFabric)
		r.With(auth.RequireCapability("ipam:fabrics:delete")).Delete("/fabrics/{id}", h.deleteFabric)

		r.With(auth.RequireCapability("ipam:vrfs:create")).Post("/vrfs", h.createVrf)
		r.With(auth.RequireCapability("ipam:vrfs:update")).Patch("/vrfs/{id}", h.updateVrf)
		r.With(auth.RequireCapability("ipam:vrfs:delete")).Delete("/vrfs/{id}", h.deleteVrf)

		r.With(auth.RequireCapability("ipam:vrf-bgp-peers:create")).Post("/vrf-bgp-peers", h.createVrfBgpPeer)
		r.With(auth.RequireCapability("ipam:vrf-bgp-peers:update")).Patch("/vrf-bgp-peers/{id}", h.updateVrfBgpPeer)
		r.With(auth.RequireCapability("ipam:vrf-bgp-peers:delete")).Delete("/vrf-bgp-peers/{id}", h.deleteVrfBgpPeer)

		r.With(auth.RequireCapability("ipam:supernets:create")).Post("/supernets", h.createSupernet)
		r.With(auth.RequireCapability("ipam:supernets:update")).Patch("/supernets/{id}", h.updateSupernet)
		r.With(auth.RequireCapability("ipam:supernets:delete")).Delete("/supernets/{id}", h.deleteSupernet)
		// Move endpoint — relocates a tenant-owned supernet out of the
		// LIR landing fabric. Same capability as the regular update;
		// move.go layers source-side guards (landing-fabric, owner-org,
		// no children) on top.
		r.With(auth.RequireCapability("ipam:supernets:update")).Post("/supernets/{id}/move", h.moveSupernet)

		r.With(auth.RequireCapability("ipam:subnets:create")).Post("/subnets", h.createSubnet)
		r.With(auth.RequireCapability("ipam:bulk:execute")).Post("/subnets/bulk", h.bulkCreateSubnets)
		r.With(auth.RequireCapability("ipam:subnets:update")).Patch("/subnets/{id}", h.updateSubnet)
		r.With(auth.RequireCapability("ipam:subnets:delete")).Delete("/subnets/{id}", h.deleteSubnet)

		r.With(auth.RequireCapability("ipam:addresses:create")).Post("/addresses", h.createAddress)
		r.With(auth.RequireCapability("ipam:bulk:execute")).Post("/addresses/bulk", h.bulkCreateAddresses)
		r.With(auth.RequireCapability("ipam:addresses:update")).Patch("/addresses/{id}", h.updateAddress)
		r.With(auth.RequireCapability("ipam:addresses:delete")).Delete("/addresses/{id}", h.deleteAddress)

		r.With(auth.RequireCapability("ipam:overlays:create")).Post("/overlays", h.createOverlay)
		r.With(auth.RequireCapability("ipam:overlays:update")).Patch("/overlays/{id}", h.updateOverlay)
		r.With(auth.RequireCapability("ipam:overlays:delete")).Delete("/overlays/{id}", h.deleteOverlay)

		r.With(auth.RequireCapability("ipam:vnis:create")).Post("/vnis", h.createVni)
		r.With(auth.RequireCapability("ipam:vnis:update")).Patch("/vnis/{id}", h.updateVni)
		r.With(auth.RequireCapability("ipam:vnis:delete")).Delete("/vnis/{id}", h.deleteVni)

		r.With(auth.RequireCapability("ipam:vteps:create")).Post("/vteps", h.createVtep)
		r.With(auth.RequireCapability("ipam:vteps:update")).Patch("/vteps/{id}", h.updateVtep)
		r.With(auth.RequireCapability("ipam:vteps:delete")).Delete("/vteps/{id}", h.deleteVtep)

		r.With(auth.RequireCapability("ipam:vtep-memberships:create")).Post("/vtep-memberships", h.createVtepMembership)
		r.With(auth.RequireCapability("ipam:vtep-memberships:delete")).Delete("/vtep-memberships/{id}", h.deleteVtepMembership)

		r.With(auth.RequireCapability("ipam:dhcp-servers:create")).Post("/dhcp/servers", h.createDhcpServer)
		r.With(auth.RequireCapability("ipam:dhcp-servers:update")).Patch("/dhcp/servers/{id}", h.updateDhcpServer)
		r.With(auth.RequireCapability("ipam:dhcp-servers:delete")).Delete("/dhcp/servers/{id}", h.deleteDhcpServer)

		// DHCP scope-management capabilities. Pulled into constants
		// so the per-scope (PR 5) and bulk (PR 6) routes that share
		// these literals don't trip SonarCloud's S1192 duplicate-
		// literal threshold once the cron PR adds two more routes
		// on the same caps.
		const (
			capDhcpScopesPush = "ipam:dhcp-scopes:push"
			capDhcpScopesRead = "ipam:dhcp-scopes:read"
		)

		// DHCP per-scope push surface (PR 5 of the DHCP push port).
		// Three thin wrappers around the orchestrators in
		// internal/dhcp/push and internal/dhcp/diff. ABAC resolves
		// the scope's transitive fabric_id via the 2-hop
		// GetDhcpScopeFabricID lookup before each call. See
		// dhcp_push.go for the handler bodies.
		r.With(auth.RequireCapability(capDhcpScopesPush)).Post("/dhcp/scopes/{id}/push", h.pushDhcpScope)
		r.With(auth.RequireCapability(capDhcpScopesRead)).Get("/dhcp/scopes/{id}/diff", h.diffDhcpScope)
		r.With(auth.RequireCapability(capDhcpScopesRead)).Get("/dhcp/scopes/{id}/push-history", h.listDhcpScopePushHistory)

		// DHCP bulk push surface (PR 6 of the DHCP push port). Three
		// thin wrappers around the bulk orchestrators in
		// internal/dhcp/push (push-all, push-drifted) and
		// internal/dhcp/diff (diff-all). ABAC: server-fabric (1-hop),
		// distinct from the per-scope endpoints' 2-hop lookup because
		// the URL already carries server_id. See dhcp_bulk.go.
		r.With(auth.RequireCapability(capDhcpScopesPush)).Post("/dhcp/servers/{id}/scopes/push-all", h.pushAllDhcpScopes)
		r.With(auth.RequireCapability(capDhcpScopesPush)).Post("/dhcp/servers/{id}/scopes/push-drifted", h.pushDriftedDhcpScopes)
		r.With(auth.RequireCapability(capDhcpScopesRead)).Get("/dhcp/servers/{id}/scopes/diff-all", h.diffAllDhcpScopes)

		// DHCP scope templates (PR 8). Five-route CRUD on the
		// reusable option-bundle + timer defaults that DhcpScope
		// rows inherit via template_id. Distinct capability family
		// (ipam:dhcp-scope-templates:*) from the scope and server
		// caps; operators commonly grant template-edit to one team
		// and scope-edit to another. See dhcp_scope_templates.go.
		const (
			capDhcpTemplatesRead   = "ipam:dhcp-scope-templates:read"
			capDhcpTemplatesCreate = "ipam:dhcp-scope-templates:create"
			capDhcpTemplatesUpdate = "ipam:dhcp-scope-templates:update"
			capDhcpTemplatesDelete = "ipam:dhcp-scope-templates:delete"
			pathDhcpTemplateByID   = "/dhcp/scope-templates/{id}"
		)
		r.With(auth.RequireCapability(capDhcpTemplatesRead)).Get("/dhcp/scope-templates", h.listDhcpScopeTemplates)
		r.With(auth.RequireCapability(capDhcpTemplatesRead)).Get(pathDhcpTemplateByID, h.getDhcpScopeTemplate)
		r.With(auth.RequireCapability(capDhcpTemplatesCreate)).Post("/dhcp/scope-templates", h.createDhcpScopeTemplate)
		r.With(auth.RequireCapability(capDhcpTemplatesUpdate)).Patch(pathDhcpTemplateByID, h.updateDhcpScopeTemplate)
		r.With(auth.RequireCapability(capDhcpTemplatesDelete)).Delete(pathDhcpTemplateByID, h.deleteDhcpScopeTemplate)

		// DHCP fleet drift-summary (PR 9). Read-only roll-up; ABAC
		// scopes by ipam:dhcp-scopes:read (same gate list_dhcp_servers
		// uses). Empty-scope and empty-fleet branches both short-
		// circuit to the zero-fleet shape. See dhcp_drift_summary.go.
		r.With(auth.RequireCapability(capDhcpScopesRead)).Get("/dhcp/drift-summary", h.dhcpDriftSummary)

		// DHCP scope read surface (PR 10). LIST per server + GET single.
		r.With(auth.RequireCapability(capDhcpScopesRead)).Get("/dhcp/servers/{id}/scopes", h.listDhcpScopes)
		r.With(auth.RequireCapability(capDhcpScopesRead)).Get("/dhcp/scopes/{id}", h.getDhcpScope)

		// DHCP scope mutations (PR 11). CREATE under the server URL,
		// PATCH/DELETE/RESTORE on the scope URL. DELETE runs
		// push.DeleteScopeFromKea best-effort before tombstoning;
		// RESTORE does not re-push (operator runs /push explicitly).
		// See dhcp_scope_mutations.go.
		const (
			capDhcpScopesCreate = "ipam:dhcp-scopes:create"
			capDhcpScopesUpdate = "ipam:dhcp-scopes:update"
			capDhcpScopesDelete = "ipam:dhcp-scopes:delete"
			pathDhcpScopeByID   = "/dhcp/scopes/{id}"
		)
		r.With(auth.RequireCapability(capDhcpScopesCreate)).Post("/dhcp/servers/{id}/scopes", h.createDhcpScope)
		r.With(auth.RequireCapability(capDhcpScopesUpdate)).Patch(pathDhcpScopeByID, h.updateDhcpScope)
		r.With(auth.RequireCapability(capDhcpScopesDelete)).Delete(pathDhcpScopeByID, h.deleteDhcpScope)
		r.With(auth.RequireCapability(capDhcpScopesDelete)).Post("/dhcp/scopes/{id}/restore", h.restoreDhcpScope)

		// DHCP reservation ↔ IPAM reconciliation (PR 12). Read-only
		// classification report. Distinct capability so operators
		// can grant the cross-check view without granting the
		// mutating sync (PR 13). See dhcp_reconcile.go.
		r.With(auth.RequireCapability("ipam:dhcp-scopes:reconcile")).Get("/dhcp/scopes/{id}/reconcile", h.reconcileDhcpScope)

		// Reconcile sync (PR 13) — mutating IPAM materialization.
		// Distinct capability so operators who can see the cross-
		// check (PR 12) may not be the ones authorized to mutate.
		r.With(auth.RequireCapability("ipam:dhcp-scopes:reconcile-sync")).Post("/dhcp/scopes/{id}/reconcile/sync", h.reconcileSyncDhcpScope)

		// On-demand DHCP server sync (PR 17). Same code path the
		// dhcp_sync cron uses, exposed manually for operators who
		// just edited a server config. Capability matches Python's
		// :update (api/ipam.py:1848).
		r.With(auth.RequireCapability("ipam:dhcp-servers:update")).Post("/dhcp/servers/{id}/sync", h.syncDhcpServer)
	})
}

type vrfBgpPeersPage = httpx.Page[dbq.ListVrfBgpPeersRow]

func (h *Handler) listVrfBgpPeers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, "ipam:vrf-bgp-peers:read")
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.ListVrfBgpPeersRow](limit, offset))
		return
	}
	params := dbq.ListVrfBgpPeersParams{
		Limit:          limit,
		Offset:         offset,
		AddressFamily:  strPtr(q.Get("address_family")),
		ScopeFabricIds: scopeIds,
	}
	if v := q.Get("vrf_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "vrf_id is not a uuid")
			return
		}
		params.VrfID = &id
	}
	if v := q.Get("bgp_peer_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "bgp_peer_id is not a uuid")
			return
		}
		params.BgpPeerID = &id
	}
	items, err := h.Q.ListVrfBgpPeers(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountVrfBgpPeers(r.Context(), dbq.CountVrfBgpPeersParams{
		VrfID: params.VrfID, BgpPeerID: params.BgpPeerID, AddressFamily: params.AddressFamily,
		ScopeFabricIds: scopeIds,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, vrfBgpPeersPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

// ---- VRFs ----

type vrfsPage = httpx.Page[dbq.Vrf]

func (h *Handler) listVrfs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, capVrfsRead)
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.Vrf](limit, offset))
		return
	}
	params := dbq.ListVrfsParams{Limit: limit, Offset: offset, ScopeFabricIds: scopeIds}
	if v := q.Get("fabric_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "fabric_id is not a uuid")
			return
		}
		params.FabricID = &id
	}
	items, err := h.Q.ListVrfs(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountVrfs(r.Context(), dbq.CountVrfsParams{FabricID: params.FabricID, ScopeFabricIds: scopeIds})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, vrfsPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

func (h *Handler) getVrf(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	v, err := h.Q.GetVrf(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "vrf not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if !h.enforceFabric(w, r, v.FabricID, capVrfsRead) {
		return
	}
	httpx.JSON(w, http.StatusOK, v)
}

// ---- Subnets ----

type subnetsPage = httpx.Page[dbq.ListSubnetsRow]

func (h *Handler) listSubnets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, capSubnetsRead)
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.ListSubnetsRow](limit, offset))
		return
	}
	params := dbq.ListSubnetsParams{Limit: limit, Offset: offset, Purpose: strPtr(q.Get("purpose")), ScopeFabricIds: scopeIds}
	for _, f := range []struct {
		key string
		dst **uuid.UUID
	}{
		{"fabric_id", &params.FabricID},
		{"vrf_id", &params.VrfID},
		{"site_id", &params.SiteID},
	} {
		if v := q.Get(f.key); v != "" {
			id, err := uuid.Parse(v)
			if err != nil {
				httpx.Error(w, http.StatusBadRequest, f.key+" is not a uuid")
				return
			}
			*f.dst = &id
		}
	}
	items, err := h.Q.ListSubnets(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountSubnets(r.Context(), dbq.CountSubnetsParams{
		FabricID: params.FabricID, VrfID: params.VrfID, SiteID: params.SiteID, Purpose: params.Purpose,
		ScopeFabricIds: scopeIds,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, subnetsPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

func (h *Handler) getSubnet(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	s, err := h.Q.GetSubnet(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "subnet not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if !h.enforceFabric(w, r, s.FabricID, capSubnetsRead) {
		return
	}
	httpx.JSON(w, http.StatusOK, s)
}

// ---- IP Addresses ----

type addressesPage = httpx.Page[dbq.ListIPAddressesRow]

func (h *Handler) listAddresses(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, capAddressesRead)
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.ListIPAddressesRow](limit, offset))
		return
	}
	params := dbq.ListIPAddressesParams{
		Limit: limit, Offset: offset,
		Role: strPtr(q.Get("role")), Status: strPtr(q.Get("status")),
		ScopeFabricIds: scopeIds,
	}
	for _, f := range []struct {
		key string
		dst **uuid.UUID
	}{
		{"subnet_id", &params.SubnetID},
		{"asset_id", &params.AssetID},
	} {
		if v := q.Get(f.key); v != "" {
			id, err := uuid.Parse(v)
			if err != nil {
				httpx.Error(w, http.StatusBadRequest, f.key+" is not a uuid")
				return
			}
			*f.dst = &id
		}
	}
	items, err := h.Q.ListIPAddresses(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountIPAddresses(r.Context(), dbq.CountIPAddressesParams{
		SubnetID: params.SubnetID, AssetID: params.AssetID,
		Role: params.Role, Status: params.Status,
		ScopeFabricIds: scopeIds,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, addressesPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

func (h *Handler) getAddress(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	fid, ok := h.lookupFabricID(w, r.Context(), func(ctx context.Context) (uuid.UUID, error) {
		return h.Q.GetIPAddressFabricID(ctx, id)
	}, "ip address not found")
	if !ok || !h.enforceFabric(w, r, fid, capAddressesRead) {
		return
	}
	a, err := h.Q.GetIPAddress(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "ip address not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, a)
}

// ---- Fabrics ----

type fabricsPage = httpx.Page[dbq.Fabric]

func (h *Handler) listFabrics(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, capFabricsRead)
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.Fabric](limit, offset))
		return
	}
	params := dbq.ListFabricsParams{Limit: limit, Offset: offset, Enclave: strPtr(q.Get("enclave")), ScopeFabricIds: scopeIds}
	items, err := h.Q.ListFabrics(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountFabrics(r.Context(), dbq.CountFabricsParams{Enclave: params.Enclave, ScopeFabricIds: scopeIds})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, fabricsPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

func (h *Handler) getFabric(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	f, err := h.Q.GetFabric(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "fabric not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if !h.enforceFabric(w, r, f.ID, capFabricsRead) {
		return
	}
	httpx.JSON(w, http.StatusOK, f)
}

// ---- Supernets ----

type supernetsPage = httpx.Page[dbq.ListSupernetsRow]

// parentFilter computes the (mode, id) pair the SQL CASE expects.
// Python semantics:
//   - top_level=true                       → mode='null'
//   - parent_supernet_id="null" (literal)  → mode='null'
//   - parent_supernet_id=<uuid>            → mode='eq', id=<uuid>
//   - neither                              → mode='any'
//
// top_level wins if both are present.
func parentFilter(q map[string][]string) (mode string, id *uuid.UUID, err error) {
	if first(q, "top_level") == "true" || first(q, "top_level") == "1" {
		return "null", nil, nil
	}
	raw := first(q, "parent_supernet_id")
	switch raw {
	case "":
		return "any", nil, nil
	case "null":
		return "null", nil, nil
	}
	u, parseErr := uuid.Parse(raw)
	if parseErr != nil {
		return "", nil, parseErr
	}
	return "eq", &u, nil
}

func (h *Handler) listSupernets(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	mode, parentID, err := parentFilter(q)
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "parent_supernet_id is not a uuid or 'null'")
		return
	}
	scopeIds, ok := scopedListFilter(r, capSupernetsRead)
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.ListSupernetsRow](limit, offset))
		return
	}
	params := dbq.ListSupernetsParams{
		Limit: limit, Offset: offset,
		ParentFilterMode: mode, ParentSupernetID: parentID,
		ScopeFabricIds: scopeIds,
	}
	if v := q.Get("fabric_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "fabric_id is not a uuid")
			return
		}
		params.FabricID = &id
	}
	if v := q.Get("vrf_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "vrf_id is not a uuid")
			return
		}
		params.VrfID = &id
	}
	items, err := h.Q.ListSupernets(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountSupernets(r.Context(), dbq.CountSupernetsParams{
		FabricID: params.FabricID, VrfID: params.VrfID,
		ParentFilterMode: params.ParentFilterMode, ParentSupernetID: params.ParentSupernetID,
		ScopeFabricIds: scopeIds,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, supernetsPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

func (h *Handler) getSupernet(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, http.StatusBadRequest, "id is not a uuid")
		return
	}
	s, err := h.Q.GetSupernet(r.Context(), id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			httpx.Error(w, http.StatusNotFound, "supernet not found")
			return
		}
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	if !h.enforceFabric(w, r, s.FabricID, capSupernetsRead) {
		return
	}
	httpx.JSON(w, http.StatusOK, s)
}

// ---- Overlays ----

type overlaysPage = httpx.Page[dbq.Overlay]

func (h *Handler) listOverlays(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, "ipam:overlays:read")
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.Overlay](limit, offset))
		return
	}
	params := dbq.ListOverlaysParams{Limit: limit, Offset: offset, ScopeFabricIds: scopeIds}
	if v := q.Get("fabric_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "fabric_id is not a uuid")
			return
		}
		params.FabricID = &id
	}
	items, err := h.Q.ListOverlays(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountOverlays(r.Context(), dbq.CountOverlaysParams{FabricID: params.FabricID, ScopeFabricIds: scopeIds})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, overlaysPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

// ---- VNIs ----

type vnisPage = httpx.Page[dbq.VNI]

func (h *Handler) listVnis(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, "ipam:vnis:read")
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.VNI](limit, offset))
		return
	}
	params := dbq.ListVnisParams{Limit: limit, Offset: offset, Kind: strPtr(q.Get("kind")), ScopeFabricIds: scopeIds}
	for _, f := range []struct {
		key string
		dst **uuid.UUID
	}{
		{"overlay_id", &params.OverlayID},
		{"fabric_id", &params.FabricID},
	} {
		if v := q.Get(f.key); v != "" {
			id, err := uuid.Parse(v)
			if err != nil {
				httpx.Error(w, http.StatusBadRequest, f.key+" is not a uuid")
				return
			}
			*f.dst = &id
		}
	}
	items, err := h.Q.ListVnis(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountVnis(r.Context(), dbq.CountVnisParams{
		OverlayID: params.OverlayID, FabricID: params.FabricID, Kind: params.Kind,
		ScopeFabricIds: scopeIds,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, vnisPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

// ---- VTEPs ----

type vtepsPage = httpx.Page[dbq.ListVtepsRow]

func (h *Handler) listVteps(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, "ipam:vteps:read")
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.ListVtepsRow](limit, offset))
		return
	}
	params := dbq.ListVtepsParams{Limit: limit, Offset: offset, ScopeFabricIds: scopeIds}
	for _, f := range []struct {
		key string
		dst **uuid.UUID
	}{
		{"overlay_id", &params.OverlayID},
		{"asset_id", &params.AssetID},
	} {
		if v := q.Get(f.key); v != "" {
			id, err := uuid.Parse(v)
			if err != nil {
				httpx.Error(w, http.StatusBadRequest, f.key+" is not a uuid")
				return
			}
			*f.dst = &id
		}
	}
	items, err := h.Q.ListVteps(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountVteps(r.Context(), dbq.CountVtepsParams{OverlayID: params.OverlayID, AssetID: params.AssetID, ScopeFabricIds: scopeIds})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, vtepsPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

// ---- VTEP/VNI memberships ----

type membershipsPage = httpx.Page[dbq.VtepVniMembership]

func (h *Handler) listVtepMemberships(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, "ipam:vtep-memberships:read")
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.VtepVniMembership](limit, offset))
		return
	}
	params := dbq.ListVtepMembershipsParams{Limit: limit, Offset: offset, ScopeFabricIds: scopeIds}
	for _, f := range []struct {
		key string
		dst **uuid.UUID
	}{
		{"vtep_id", &params.VtepID},
		{"vni_id", &params.VniID},
		{"overlay_id", &params.OverlayID},
	} {
		if v := q.Get(f.key); v != "" {
			id, err := uuid.Parse(v)
			if err != nil {
				httpx.Error(w, http.StatusBadRequest, f.key+" is not a uuid")
				return
			}
			*f.dst = &id
		}
	}
	items, err := h.Q.ListVtepMemberships(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountVtepMemberships(r.Context(), dbq.CountVtepMembershipsParams{
		VtepID: params.VtepID, VniID: params.VniID, OverlayID: params.OverlayID,
		ScopeFabricIds: scopeIds,
	})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, membershipsPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

// ---- DHCP servers ----

type dhcpServersPage = httpx.Page[dbq.ListDhcpServersRow]

func (h *Handler) listDhcpServers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, offset := httpx.PageBounds(q)
	scopeIds, ok := scopedListFilter(r, "ipam:dhcp-servers:read")
	if !ok {
		httpx.JSON(w, http.StatusOK, httpx.EmptyPage[dbq.ListDhcpServersRow](limit, offset))
		return
	}
	params := dbq.ListDhcpServersParams{Limit: limit, Offset: offset, ScopeFabricIds: scopeIds}
	if v := q.Get("fabric_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			httpx.Error(w, http.StatusBadRequest, "fabric_id is not a uuid")
			return
		}
		params.FabricID = &id
	}
	items, err := h.Q.ListDhcpServers(r.Context(), params)
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	total, err := h.Q.CountDhcpServers(r.Context(), dbq.CountDhcpServersParams{FabricID: params.FabricID, ScopeFabricIds: scopeIds})
	if err != nil {
		status, msg := httpx.Mapped(err)
		httpx.Error(w, status, msg)
		return
	}
	httpx.JSON(w, http.StatusOK, dhcpServersPage{Items: items, Total: total, Limit: limit, Offset: offset})
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func parseInt32(s string, def, lo, hi int32) int32 {
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	v := int32(n)
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func first(q map[string][]string, key string) string {
	if vs := q[key]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}
