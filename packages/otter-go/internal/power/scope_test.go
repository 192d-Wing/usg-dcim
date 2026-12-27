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

// Outlets are bounded at both ends: the PDU's site and the site of the
// asset it feeds.
func TestOutlets_SiteScope(t *testing.T) {
	here, there := uuid.New(), uuid.New()
	id := uuid.NewString()
	routes := []struct{ method, path, capCode string }{
		{"GET", "/power/pdus/" + id + "/outlets", capOutletsRead},
		{"POST", "/power/outlets/" + id + "/connect", capOutletsCreate},
		{"DELETE", "/power/outlets/" + id + "/connect", capOutletsDelete},
	}
	cases := []struct {
		name      string
		pdu, load uuid.UUID
		scope     auth.Scope
		allowed   bool
	}{
		{"both ends in scope", here, here, siteScope(here), true},
		{"no limit", there, there, auth.GlobalScope(), true},
		{"other site", there, there, siteScope(here), false},
		{"PDU elsewhere", there, here, siteScope(here), false},
		{"load elsewhere", here, there, siteScope(here), false},
	}
	for _, rt := range routes {
		for _, c := range cases {
			allowed := c.allowed
			if rt.method == "GET" {
				allowed = c.scope.IsGlobal || c.pdu == here // the list has no single load
			}
			f := &fakeQ{asset: dbq.GetPduAssetRow{Kind: "pdu", SiteID: c.pdu}, loadSite: c.load}
			if rt.method == "DELETE" {
				f.connByO = &dbq.PowerConnection{AssetID: uuid.New()}
			}
			rec := authtest.ServeRequest(mount(f), scopedTo(rt.capCode, c.scope), rt.method, rt.path,
				strings.NewReader(`{"asset_id":"`+uuid.NewString()+`"}`))
			if (rec.Code < 300) != allowed || (!allowed && rec.Code != http.StatusForbidden) {
				t.Errorf("%s %s: status = %d, allowed = %v: %s", rt.method, c.name, rec.Code, allowed, rec.Body)
			}
			if !allowed && f.changes != 0 {
				t.Errorf("%s %s: refused, but the connection changed", rt.method, c.name)
			}
		}
	}
}
