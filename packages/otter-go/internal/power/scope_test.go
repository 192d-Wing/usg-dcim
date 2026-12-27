package power

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/auth/authtest"
)

func scopedTo(capCode string, s auth.Scope) auth.Principal {
	return authtest.PrincipalWithScopes([]string{capCode}, map[string]auth.Scope{capCode: s})
}

func siteScope(ids ...uuid.UUID) auth.Scope {
	m := map[uuid.UUID]struct{}{}
	for _, id := range ids {
		m[id] = struct{}{}
	}
	return auth.Scope{SiteIDs: m}
}

type scopeCase struct {
	name      string
	pdu, load uuid.UUID
	scope     auth.Scope
	want      int
}

func checkOutletScope(t *testing.T, method, path, capCode string, c scopeCase) {
	t.Helper()
	f := &fakeQ{asset: dbq.GetPduAssetRow{Kind: "pdu", SiteID: c.pdu}, loadSite: c.load}
	if method == "DELETE" {
		f.connByO = &dbq.PowerConnection{AssetID: uuid.New()}
	}
	rec := authtest.ServeRequest(mount(f), scopedTo(capCode, c.scope), method, path,
		strings.NewReader(`{"asset_id":"`+uuid.NewString()+`"}`))
	if rec.Code != c.want {
		t.Errorf("%s %s: status = %d, want %d: %s", method, c.name, rec.Code, c.want, rec.Body)
	}
	if c.want == http.StatusForbidden && f.changes != 0 {
		t.Errorf("%s %s: refused, but the connection changed", method, c.name)
	}
}

func TestListOutlets_SiteScope(t *testing.T) {
	here, there := uuid.New(), uuid.New()
	for _, c := range []scopeCase{
		{"own site", here, here, siteScope(here), http.StatusOK},
		{"no limit", there, there, auth.GlobalScope(), http.StatusOK},
		{"other site", there, there, siteScope(here), http.StatusForbidden},
	} {
		checkOutletScope(t, "GET", "/power/pdus/"+uuid.NewString()+"/outlets", capOutletsRead, c)
	}
}

// Connections are bounded at both ends: the PDU's site and the site of
// the asset it feeds.
func TestChangeOutlets_SiteScope(t *testing.T) {
	here, there := uuid.New(), uuid.New()
	for _, rt := range []struct {
		method, capCode string
		ok              int
	}{
		{"POST", capOutletsCreate, http.StatusCreated},
		{"DELETE", capOutletsDelete, http.StatusNoContent},
	} {
		for _, c := range []scopeCase{
			{"both ends in scope", here, here, siteScope(here), rt.ok},
			{"no limit", there, there, auth.GlobalScope(), rt.ok},
			{"other site", there, there, siteScope(here), http.StatusForbidden},
			{"PDU elsewhere", there, here, siteScope(here), http.StatusForbidden},
			{"load elsewhere", here, there, siteScope(here), http.StatusForbidden},
		} {
			checkOutletScope(t, rt.method, "/power/outlets/"+uuid.NewString()+"/connect", rt.capCode, c)
		}
	}
}
