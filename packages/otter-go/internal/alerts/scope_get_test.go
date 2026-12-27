package alerts

import (
	"context"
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

func TestGetByID_SiteScope(t *testing.T) {
	site := uuid.New()
	for _, c := range []struct {
		name   string
		target *uuid.UUID
		scope  auth.Scope
		want   int
	}{
		{"own site", &site, siteScope(site), http.StatusOK},
		{"no limit", &site, auth.GlobalScope(), http.StatusOK},
		{"other site", &site, siteScope(uuid.New()), http.StatusForbidden},
		{"enterprise default", nil, siteScope(uuid.New()), http.StatusOK},
	} {
		q := &getByIDFakeQ{site: c.target}
		for path, capCode := range map[string]string{
			"/alerts/rules/":               capRulesRead,
			"/alerts/maintenance-windows/": capMWRead,
		} {
			rec := authtest.ServeRequest(mountWith(q), scopedTo(capCode, c.scope), "GET", path+uuid.NewString(), nil)
			if rec.Code != c.want {
				t.Errorf("%s as %s: status = %d, want %d", path, c.name, rec.Code, c.want)
			}
		}
	}
}

type getByIDFakeQ struct {
	fakeQ
	site *uuid.UUID
}

func (f *getByIDFakeQ) GetAlertRule(context.Context, uuid.UUID) (dbq.AlertRule, error) {
	return dbq.AlertRule{SiteScopeID: f.site}, nil
}

func (f *getByIDFakeQ) GetMaintenanceWindow(context.Context, uuid.UUID) (dbq.MaintenanceWindow, error) {
	return dbq.MaintenanceWindow{SiteID: f.site}, nil
}
