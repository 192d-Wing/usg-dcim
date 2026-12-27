package locations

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

// A new location belongs to its parent's site.
func TestCreate_SiteScope(t *testing.T) {
	site := uuid.New()
	id := uuid.NewString()
	for _, rt := range []struct{ path, capCode, parent string }{
		{"/buildings", capBuildingsCreate, `"site_id":"` + site.String() + `"`},
		{"/rooms", capRoomsCreate, `"building_id":"` + id + `"`},
		{"/rows", capRowsCreate, `"room_id":"` + id + `"`},
	} {
		for _, c := range []struct {
			name  string
			scope auth.Scope
			want  int
		}{
			{"own site", siteScope(site), http.StatusCreated},
			{"no limit", auth.GlobalScope(), http.StatusCreated},
			{"other site", siteScope(uuid.New()), http.StatusForbidden},
		} {
			f := &fakeQ{getBuilding: dbq.Building{SiteID: site}, siteIDForRoom: site}
			rec := authtest.ServeRequest(mount(f), scopedTo(rt.capCode, c.scope), "POST", rt.path,
				strings.NewReader(`{"name":"N","code":"C",`+rt.parent+`}`))
			if rec.Code != c.want {
				t.Errorf("%s as %s: status = %d, want %d: %s", rt.path, c.name, rec.Code, c.want, rec.Body)
			}
		}
	}
}
