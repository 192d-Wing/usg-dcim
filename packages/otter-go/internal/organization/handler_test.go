package organization

import (
	"context"
	"encoding/json"
	"fmt"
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
)

// fakeQ holds rows and filters them as the SQL does.
type fakeQ struct {
	rows    []dbq.Organization
	last    dbq.ListOrganizationsParams
	queries int // calls of any kind
	changes int // calls that write
	audit   int
	diff    string // of the last audit row
	updated dbq.UpdateOrganizationParams
}

func (f *fakeQ) InsertAuditLog(_ context.Context, a dbq.InsertAuditLogParams) error {
	f.audit++
	f.diff = string(a.DiffJson)
	return nil
}
func (f *fakeQ) inScope(scope []uuid.UUID) []dbq.Organization {
	return slices.DeleteFunc(slices.Clone(f.rows), func(o dbq.Organization) bool {
		return scope != nil && !slices.Contains(scope, o.ID)
	})
}
func (f *fakeQ) ListOrganizations(_ context.Context, a dbq.ListOrganizationsParams) ([]dbq.Organization, error) {
	f.queries++
	f.last = a
	rows := f.inScope(a.ScopeOrgIds)
	rows = rows[min(int(a.Offset), len(rows)):]
	if rows = rows[:min(int(a.Limit), len(rows))]; len(rows) == 0 {
		return nil, nil // as sqlc returns it
	}
	return rows, nil
}
func (f *fakeQ) CountOrganizations(_ context.Context, scope []uuid.UUID) (int64, error) {
	f.queries++
	return int64(len(f.inScope(scope))), nil
}
func (f *fakeQ) find(id uuid.UUID) (dbq.Organization, error) {
	f.queries++
	if i := slices.IndexFunc(f.rows, func(o dbq.Organization) bool { return o.ID == id }); i >= 0 {
		return f.rows[i], nil
	}
	return dbq.Organization{}, pgx.ErrNoRows
}
func (f *fakeQ) GetOrganization(_ context.Context, id uuid.UUID) (dbq.Organization, error) {
	return f.find(id)
}
func (f *fakeQ) CreateOrganization(_ context.Context, a dbq.CreateOrganizationParams) (dbq.Organization, error) {
	f.queries++
	f.changes++
	return dbq.Organization{ID: uuid.New(), Name: a.Name, Country: a.Country, City: a.City, AddressLine1: a.AddressLine1}, nil
}
func (f *fakeQ) UpdateOrganization(_ context.Context, a dbq.UpdateOrganizationParams) (dbq.Organization, error) {
	f.changes++
	f.updated = a
	o, err := f.find(a.ID)
	if a.Name != nil {
		o.Name = *a.Name
	}
	if a.ArinSet {
		o.ArinOrgID = a.ArinOrgID
	}
	return o, err
}
func (f *fakeQ) CountAsnsForOrganization(context.Context, uuid.UUID) (int64, error) {
	f.queries++
	return 0, nil
}
func (f *fakeQ) DeleteOrganization(context.Context, uuid.UUID) error {
	f.queries++
	f.changes++
	return nil
}

// unlimited is an administrator without a scope limit.
var unlimited = auth.Principal{Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": auth.GlobalScope()}}

// limitedTo holds caps for the given organizations only.
func limitedTo(caps []string, orgs ...uuid.UUID) auth.Principal {
	ids := map[uuid.UUID]struct{}{}
	for _, id := range orgs {
		ids[id] = struct{}{}
	}
	p := auth.Principal{Capabilities: caps, Scopes: map[string]auth.Scope{}}
	for _, c := range caps {
		p.Scopes[c] = auth.Scope{OrganizationIDs: ids}
	}
	return p
}

// mountAs serves the handler to a caller signed in as p.
func mountAs(f *fakeQ, p auth.Principal) http.Handler {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	})
	(&Handler{Q: f, Audit: f}).Mount(r)
	return r
}
func mount(f *fakeQ) http.Handler { return mountAs(f, unlimited) }
func do(t *testing.T, h http.Handler, p string) *httptest.ResponseRecorder {
	t.Helper()
	return send(h, "GET", p, "")
}
func send(h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestList_Defaults(t *testing.T) {
	f := &fakeQ{}
	rec := do(t, mount(f), "/organizations/")
	if rec.Code != 200 {
		t.Fatalf("got %d", rec.Code)
	}
	if f.last.Limit != 50 || f.last.Offset != 0 {
		t.Errorf("defaults: limit=%d offset=%d", f.last.Limit, f.last.Offset)
	}
}

func TestList_PageSizeAlias(t *testing.T) {
	f := &fakeQ{}
	do(t, mount(f), "/organizations/?page_size=5&offset=10")
	if f.last.Limit != 5 || f.last.Offset != 10 {
		t.Errorf("page_size: got limit=%d offset=%d", f.last.Limit, f.last.Offset)
	}
}

func TestGet_NotFound(t *testing.T) {
	rec := do(t, mount(&fakeQ{}), "/organizations/"+uuid.New().String())
	if rec.Code != http.StatusNotFound {
		t.Errorf("got %d", rec.Code)
	}
}

func TestGet_BadUUID(t *testing.T) {
	rec := do(t, mount(&fakeQ{}), "/organizations/x")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("got %d", rec.Code)
	}
}

// seeded returns organizations Org 0 to Org n-1, each with its own contact.
func seeded(n int) *fakeQ {
	f := &fakeQ{}
	for i := range n {
		f.rows = append(f.rows, dbq.Organization{ID: uuid.New(), Name: fmt.Sprintf("Org %d", i), AdminPocEmail: fmt.Sprintf("contact-%d@example.test", i)})
	}
	return f
}

func page(t *testing.T, rec *httptest.ResponseRecorder) (names string, total int64) {
	t.Helper()
	var body listResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if body.Items == nil {
		t.Error("items is null, want []")
	}
	var out []string
	for _, o := range body.Items {
		out = append(out, o.Name)
	}
	return strings.Join(out, ", "), body.Total
}

// Any capability whose screens use the list shows the organizations it is
// limited to, and only those. Without a limit it shows all of them.
func TestList_OrgScopedSeesOnlyMatching(t *testing.T) {
	f := seeded(3)
	for _, capability := range []string{
		"inventory:organizations:read", "inventory:organizations:update", "lir:requests:create", "lir:requests:read",
		"lir:allocations:read", "nicreg:requests:create", "nicreg:requests:read", "routing:asns:read",
		"admin:users:update", "*", "lir:*:*",
	} {
		rec := do(t, mountAs(f, limitedTo([]string{capability}, f.rows[1].ID)), "/organizations")
		if names, total := page(t, rec); names != "Org 1" || total != 1 {
			t.Errorf("%s: %q, total %d; want Org 1 only", capability, names, total)
		}
		if strings.Contains(rec.Body.String(), "contact-0") || strings.Contains(rec.Body.String(), "contact-2") {
			t.Errorf("%s: another organization's contact is in %s", capability, rec.Body)
		}
		all := auth.Principal{Capabilities: []string{capability}, Scopes: map[string]auth.Scope{capability: auth.GlobalScope()}}
		if names, total := page(t, do(t, mountAs(f, all), "/organizations")); names != "Org 0, Org 1, Org 2" || total != 3 {
			t.Errorf("%s, unlimited: %q, total %d; want all three", capability, names, total)
		}
	}
}

func TestList_TotalMatchesFilter(t *testing.T) {
	f := seeded(5)
	h := mountAs(f, limitedTo([]string{"*"}, f.rows[0].ID, f.rows[2].ID, f.rows[4].ID))
	for query, want := range map[string]string{
		"?limit=2": "Org 0, Org 2", "?limit=2&offset=2": "Org 4", "?limit=2&offset=4": "",
	} {
		if names, total := page(t, do(t, h, "/organizations"+query)); names != want || total != 3 {
			t.Errorf("%s: %q, total %d; want %q, total 3", query, names, total, want)
		}
	}
}

func TestList_NoScopeShortCircuits(t *testing.T) {
	site := auth.Scope{SiteIDs: map[uuid.UUID]struct{}{uuid.New(): {}}}
	for name, p := range map[string]auth.Principal{
		"no capability": {},
		"site only":     {Capabilities: []string{"*"}, Scopes: map[string]auth.Scope{"*": site}},
		"unlimited, unrelated capability": {Capabilities: []string{"dns:zones:read"},
			Scopes: map[string]auth.Scope{"dns:zones:read": auth.GlobalScope()}},
	} {
		f := seeded(2)
		rec := do(t, mountAs(f, p), "/organizations?limit=7&offset=3")
		if want := `{"items":[],"total":0,"limit":7,"offset":3}`; rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("%s: %d %s, want %s", name, rec.Code, rec.Body, want)
		}
		if f.queries != 0 {
			t.Errorf("%s: %d queries, want none", name, f.queries)
		}
	}
}

func TestGet_OutOfScopeIs404(t *testing.T) {
	f := seeded(2)
	h := mountAs(f, limitedTo([]string{"lir:requests:create"}, f.rows[0].ID))
	hidden, missing := do(t, h, "/organizations/"+f.rows[1].ID.String()), do(t, h, "/organizations/"+uuid.NewString())
	if hidden.Code != http.StatusNotFound || missing.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() {
		t.Errorf("hidden %d %s, missing %d %s; want the same 404", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	if f.queries != 0 {
		t.Errorf("%d queries, want none", f.queries)
	}
	if gone := do(t, mount(f), "/organizations/"+uuid.NewString()); gone.Body.String() != hidden.Body.String() {
		t.Errorf("not in the database: %s, want %s", gone.Body, hidden.Body)
	}
	if rec := do(t, h, "/organizations/"+f.rows[0].ID.String()); rec.Code != http.StatusOK {
		t.Errorf("own organization: %d %s", rec.Code, rec.Body)
	}
}

func TestUpdate_OutOfScopeIs404(t *testing.T) {
	f := seeded(2)
	p := limitedTo([]string{"inventory:organizations:update"}, f.rows[0].ID)
	// Seeing an organization is not enough to change it.
	p.Capabilities = append(p.Capabilities, "inventory:organizations:read")
	p.Scopes["inventory:organizations:read"] = auth.GlobalScope()
	h := mountAs(f, p)
	for _, body := range []string{`{"name":"x"}`, `{}`, `{`} {
		hidden := send(h, "PATCH", "/organizations/"+f.rows[1].ID.String(), body)
		missing := send(h, "PATCH", "/organizations/"+uuid.NewString(), body)
		if hidden.Code != http.StatusNotFound || hidden.Body.String() != missing.Body.String() || missing.Code != http.StatusNotFound {
			t.Errorf("%s: hidden %d %s, missing %d %s; want the same 404", body, hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
		if strings.Contains(hidden.Body.String(), "contact-") {
			t.Errorf("contact in %s", hidden.Body)
		}
	}
	if f.queries != 0 || f.changes != 0 || f.audit != 0 {
		t.Errorf("%d queries, %d changes, %d audit rows; want none", f.queries, f.changes, f.audit)
	}
}

func TestUpdate_OwnOrganization(t *testing.T) {
	f := seeded(2)
	for name, p := range map[string]auth.Principal{
		"limited": limitedTo([]string{"inventory:organizations:update"}, f.rows[0].ID), "unlimited": unlimited,
	} {
		f.changes, f.audit = 0, 0
		rec := send(mountAs(f, p), "PATCH", "/organizations/"+f.rows[0].ID.String(), `{"city":"x"}`)
		if rec.Code != http.StatusOK || f.changes != 1 || f.audit != 1 {
			t.Errorf("%s: %d %s, %d changes, %d audit rows", name, rec.Code, rec.Body, f.changes, f.audit)
		}
	}
}

// Role mappings find an organization by its name, and ARIN by its handle, so
// a limited administrator can send both back but not change them.
func TestUpdate_NameAndArinNeedUnlimited(t *testing.T) {
	const update = "inventory:organizations:update"
	f := seeded(1)
	f.rows[0].Name = "Acme"
	own, handle, empty := f.rows[0].ID, "ACME-1", ""
	limited := limitedTo([]string{update}, own)
	mixed := limitedTo([]string{update}, own)
	mixed.Capabilities = append(mixed.Capabilities, "*")
	mixed.Scopes["*"] = auth.GlobalScope()
	for _, tc := range []struct {
		name string
		p    auth.Principal
		arin *string // stored
		body string
		want int
	}{
		{"rename", limited, nil, `{"name":"Globex"}`, 403},
		{"rename, other case", limited, nil, `{"name":"acme"}`, 403},
		{"set handle", limited, nil, `{"arin_org_id":"ACME-2"}`, 403},
		{"change handle", limited, &handle, `{"arin_org_id":"ACME-2"}`, 403},
		{"clear handle", limited, &handle, `{"arin_org_id":null}`, 403},
		{"clear handle with a wrong type", limited, &handle, `{"arin_org_id":5}`, 403},
		{"rename with an allowed change", limited, nil, `{"name":"Globex","city":"x"}`, 403},
		{"form without a change", limited, &handle, `{"name":"Acme","arin_org_id":"ACME-1","city":"x"}`, 200},
		{"form without a handle", limited, nil, `{"name":"Acme","arin_org_id":null,"city":"x"}`, 200},
		{"form, empty handle stored", limited, &empty, `{"name":"Acme","arin_org_id":null,"city":"x"}`, 200},
		{"unlimited", unlimited, &handle, `{"name":"Globex","arin_org_id":null}`, 200},
		{"unlimited with a narrower role", mixed, &handle, `{"name":"Globex","arin_org_id":null}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.rows[0].ArinOrgID, f.changes, f.audit = tc.arin, 0, 0
			rec := send(mountAs(f, tc.p), "PATCH", "/organizations/"+own.String(), tc.body)
			changed := 0
			if tc.want == 200 {
				changed = 1
			}
			if rec.Code != tc.want || f.changes != changed || f.audit != changed {
				t.Fatalf("%d %s, %d changes, %d audit rows; want %d", rec.Code, rec.Body, f.changes, f.audit, tc.want)
			}
			// Unchanged values are not written: that could undo a change made meanwhile.
			if writes := f.updated.Name != nil || f.updated.ArinSet; changed == 1 && writes != (tc.name[:4] == "unli") {
				t.Errorf("writes name or handle = %v", writes)
			}
		})
	}
}

// The row shows who an organization was before, and only when that changed.
func TestUpdate_AuditsIdentity(t *testing.T) {
	handle := "ACME-1"
	for body, want := range map[string]string{
		`{"name":"Globex"}`:                               `{"name":{"new":"Globex","old":"Acme"}}`,
		`{"arin_org_id":"ACME-2"}`:                        `{"arin_org_id":{"new":"ACME-2","old":"ACME-1"}}`,
		`{"arin_org_id":null,"name":"Acme"}`:              `{"arin_org_id":{"new":null,"old":"ACME-1"}}`,
		`{"arin_org_id":"ACME-1","name":"Acme"}`:          ``,
		`{"city":"x","admin_poc_email":"a@example.test"}`: ``,
	} {
		f := seeded(1)
		f.rows[0].Name, f.rows[0].ArinOrgID = "Acme", &handle
		if rec := send(mount(f), "PATCH", "/organizations/"+f.rows[0].ID.String(), body); rec.Code != 200 || f.audit != 1 || f.diff != want {
			t.Errorf("%s: %d, %d audit rows, diff %s; want %s", body, rec.Code, f.audit, f.diff, want)
		}
	}
	f := seeded(1)
	if rec := send(mount(f), "PATCH", "/organizations/"+uuid.NewString(), `{"name":"x"}`); rec.Code != 404 || f.audit != 0 {
		t.Errorf("missing: %d, %d audit rows", rec.Code, f.audit)
	}
}

func TestCreateDelete_NeedUnlimited(t *testing.T) {
	const create = `{"name":"n","address_line1":"a","city":"c","country":"US","admin_poc_name":"a","admin_poc_email":"a",
		"tech_poc_name":"t","tech_poc_email":"t","abuse_poc_name":"b","abuse_poc_email":"b"}`
	f := seeded(1)
	own := f.rows[0].ID
	for _, rq := range []struct {
		method, path, body string
		ok                 int
	}{
		{"POST", "/organizations", create, http.StatusCreated},
		{"DELETE", "/organizations/" + own.String(), "", http.StatusNoContent},
	} {
		f.changes, f.audit = 0, 0
		if rec := send(mountAs(f, limitedTo([]string{"*"}, own)), rq.method, rq.path, rq.body); rec.Code != http.StatusForbidden || f.changes != 0 || f.audit != 0 {
			t.Errorf("limited %s: %d %s, %d changes, %d audit rows", rq.method, rec.Code, rec.Body, f.changes, f.audit)
		}
		if rec := send(mount(f), rq.method, rq.path, rq.body); rec.Code != rq.ok || f.changes != 1 || f.audit != 1 {
			t.Errorf("unlimited %s: %d %s, %d changes, %d audit rows", rq.method, rec.Code, rec.Body, f.changes, f.audit)
		}
	}
}

func TestList_MissingPrincipalIs401(t *testing.T) {
	f := seeded(1)
	r := chi.NewRouter()
	(&Handler{Q: f}).Mount(r)
	for _, path := range []string{"/organizations", "/organizations/" + f.rows[0].ID.String()} {
		if rec := do(t, r, path); rec.Code != http.StatusUnauthorized || f.queries != 0 {
			t.Errorf("GET %s: %d %s, %d queries", path, rec.Code, rec.Body, f.queries)
		}
	}
}
