package bgp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/auth/authtest"
)

// asnFake holds one ASN and updates it as the SQL does.
type asnFake struct {
	fakeQ
	asn       dbq.Asn
	saved     bool
	audited   int
	existsErr error
}

func (f *asnFake) UpdateAsn(_ context.Context, a dbq.UpdateAsnParams) (dbq.Asn, error) {
	owner := f.asn.OrganizationID
	if a.ID != f.asn.ID || (a.ScopeOrgIds != nil && a.OrgSet && a.OrganizationID == nil &&
		owner != nil && !slices.Contains(a.ScopeOrgIds, *owner)) {
		return dbq.Asn{}, pgx.ErrNoRows
	}
	f.saved = true
	if a.OrgSet {
		f.asn.OrganizationID = a.OrganizationID
	}
	return f.asn, nil
}
func (f *asnFake) AsnExists(_ context.Context, id uuid.UUID) (bool, error) {
	return id == f.asn.ID, f.existsErr
}
func (f *asnFake) InsertAuditLog(context.Context, dbq.InsertAuditLogParams) error {
	f.audited++
	return nil
}

func TestUpdateAsn_HiddenOwner(t *testing.T) {
	own, hidden, missing := uuid.New(), uuid.New(), uuid.New()
	update := "routing:asns:update"
	limited := func(codes ...string) auth.Principal {
		scopes := map[string]auth.Scope{}
		for _, c := range codes {
			scopes[c] = auth.Scope{OrganizationIDs: map[uuid.UUID]struct{}{own: {}}}
		}
		return authtest.PrincipalWithScopes(codes, scopes)
	}
	// May change every ASN, but sees one organization, through another role.
	mixed := limited("lir:requests:create")
	mixed.Capabilities = append(mixed.Capabilities, update)
	mixed.Scopes[update] = auth.GlobalScope()
	const clearIt = `{"organization_id":null}`

	for name, tc := range map[string]struct {
		p         auth.Principal
		owner     *uuid.UUID
		id        *uuid.UUID // of the ASN asked for, when not the stored one
		body      string
		existsErr error
		want      int
		after     *uuid.UUID
	}{
		"hidden owner":                       {p: limited("routing:asns:*"), owner: &hidden, body: clearIt, want: 409, after: &hidden},
		"sees another through another role":  {p: mixed, owner: &hidden, body: clearIt, want: 409, after: &hidden},
		"sees no organization":               {p: authtest.PrincipalWithCaps(update), owner: &hidden, body: clearIt, want: 409, after: &hidden},
		"own organization":                   {p: limited("routing:asns:*"), owner: &own, body: clearIt, want: 200},
		"no owner":                           {p: limited("routing:asns:*"), body: clearIt, want: 200},
		"unlimited":                          {p: authtest.PrincipalWithCaps("routing:asns:*"), owner: &hidden, body: clearIt, want: 200},
		"owner not sent":                     {p: limited("routing:asns:*"), owner: &hidden, body: `{"name":"n"}`, want: 200, after: &hidden},
		"hidden owner sent unchanged":        {p: limited("routing:asns:*"), owner: &hidden, body: `{"organization_id":"` + hidden.String() + `"}`, want: 200, after: &hidden},
		"hidden owner replaced":              {p: limited("routing:asns:*"), owner: &hidden, body: `{"organization_id":"` + own.String() + `"}`, want: 200, after: &own},
		"missing ASN":                        {p: limited("routing:asns:*"), owner: &hidden, id: &missing, body: clearIt, want: 404, after: &hidden},
		"missing ASN, owner not sent":        {p: limited("routing:asns:*"), owner: &hidden, id: &missing, body: `{}`, want: 404, after: &hidden},
		"hidden owner, second lookup failed": {p: limited("routing:asns:*"), owner: &hidden, body: clearIt, existsErr: errors.New("down"), want: 500, after: &hidden},
	} {
		t.Run(name, func(t *testing.T) {
			f := &asnFake{asn: dbq.Asn{ID: uuid.New(), OrganizationID: tc.owner}, existsErr: tc.existsErr}
			id := f.asn.ID
			if tc.id != nil {
				id = *tc.id
			}
			r := chi.NewRouter()
			(&Handler{Q: f, Audit: f}).Mount(r)
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, authtest.Request("PATCH", "/bgp/asns/"+id.String(), tc.p, strings.NewReader(tc.body)))
			if rec.Code != tc.want {
				t.Errorf("status = %d %s, want %d", rec.Code, rec.Body, tc.want)
			}
			if ok := tc.want == http.StatusOK; f.saved != ok || (f.audited == 1) != ok {
				t.Errorf("saved = %v, %d audit rows, want success = %v", f.saved, f.audited, ok)
			}
			if got := f.asn.OrganizationID; (got == nil) != (tc.after == nil) || (got != nil && *got != *tc.after) {
				t.Errorf("owner = %v, want %v", got, tc.after)
			}
			if rec.Code >= 400 && strings.Contains(rec.Body.String(), hidden.String()) {
				t.Errorf("the refusal names the owner: %s", rec.Body)
			}
		})
	}
}
