package telemetry

import (
	"net/http"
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

func TestSeries_SiteScope(t *testing.T) {
	site := uuid.New()
	path := "/telemetry/series?metric=m&asset_id=" + uuid.NewString() + "&site_id=" + site.String()
	for _, c := range []struct {
		name  string
		scope auth.Scope
		want  int
	}{
		{"own site", siteScope(site), http.StatusOK},
		{"no limit", auth.GlobalScope(), http.StatusOK},
		{"other site", siteScope(uuid.New()), http.StatusForbidden},
	} {
		f := &fakeQ{}
		rec := authtest.ServeRequest(mount(f), scopedTo(capMetricsRead, c.scope), "GET", path, nil)
		if rec.Code != c.want {
			t.Errorf("%s: status = %d, want %d", c.name, rec.Code, c.want)
		}
		if c.want != http.StatusOK && f.last != (dbq.GetTelemetrySeriesParams{}) {
			t.Errorf("%s: refused, but the readings were queried", c.name)
		}
	}
}
