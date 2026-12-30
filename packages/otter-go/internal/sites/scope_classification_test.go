package sites

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

// PR 61 — site create rejects callers tagging the site with an enclave
// or classification they don't own.

func mountWith(q *fakeQuerier) http.Handler {
	r := chi.NewRouter()
	(&Handler{Q: q}).Mount(r)
	return r
}

func TestSiteCreate_EnclaveOutsideScope_403(t *testing.T) {
	q := &fakeQuerier{}
	h := mountWith(q)

	p := auth.Principal{
		Capabilities: []string{"inventory:sites:create"},
		Scopes: map[string]auth.Scope{
			"inventory:sites:create": {Enclaves: map[string]struct{}{"niprnet": {}}},
		},
	}
	body := `{"region_id":"` + uuid.New().String() + `","name":"S1","code":"AAA","enclave":"siprnet"}`
	req := httptest.NewRequest("POST", "/sites", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403 (body=%q)", rec.Code, rec.Body.String())
	}
}

func TestSiteCreate_ClassificationOutsideScope_403(t *testing.T) {
	q := &fakeQuerier{}
	h := mountWith(q)

	p := auth.Principal{
		Capabilities: []string{"inventory:sites:create"},
		Scopes: map[string]auth.Scope{
			"inventory:sites:create": {Classifications: map[string]struct{}{"unclassified": {}}},
		},
	}
	body := `{"region_id":"` + uuid.New().String() + `","name":"S1","code":"AAA","classification":"secret"}`
	req := httptest.NewRequest("POST", "/sites", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403 (body=%q)", rec.Code, rec.Body.String())
	}
}

// Scoped principal with no enclave dim trying to create an unlabeled
// site (no enclave field) — must be refused per "unlabeled = global only".
func TestSiteCreate_NilEnclave_ScopedRefused(t *testing.T) {
	q := &fakeQuerier{}
	h := mountWith(q)

	p := auth.Principal{
		Capabilities: []string{"inventory:sites:create"},
		Scopes: map[string]auth.Scope{
			"inventory:sites:create": {Enclaves: map[string]struct{}{"niprnet": {}}},
		},
	}
	// No enclave / classification in body.
	body := `{"region_id":"` + uuid.New().String() + `","name":"S1","code":"AAA"}`
	req := httptest.NewRequest("POST", "/sites", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403 (body=%q)", rec.Code, rec.Body.String())
	}
}

func TestSiteCreate_GlobalPrincipalAllowsAnyTag(t *testing.T) {
	q := &fakeQuerier{}
	h := mountWith(q)

	p := auth.Principal{Capabilities: []string{"*"}}
	body := `{"region_id":"` + uuid.New().String() + `","name":"S1","code":"AAA","enclave":"siprnet","classification":"secret"}`
	req := httptest.NewRequest("POST", "/sites", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d, want 201 (body=%q)", rec.Code, rec.Body.String())
	}
}

func TestSiteCreate_ScopedAndInScope_OK(t *testing.T) {
	q := &fakeQuerier{}
	h := mountWith(q)

	region := uuid.New()
	p := auth.Principal{
		Capabilities: []string{"inventory:sites:create"},
		Scopes: map[string]auth.Scope{
			"inventory:sites:create": {
				Enclaves:        map[string]struct{}{"niprnet": {}},
				Classifications: map[string]struct{}{"unclassified": {}},
				RegionIDs:       map[uuid.UUID]struct{}{region: {}},
			},
		},
	}
	body := `{"region_id":"` + region.String() + `","name":"S1","code":"AAA","enclave":"niprnet","classification":"unclassified"}`
	req := httptest.NewRequest("POST", "/sites", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(auth.WithPrincipal(req.Context(), p))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d, want 201 (body=%q)", rec.Code, rec.Body.String())
	}
}

// Who a site belongs to decides who can see it, so only an unlimited grant
// sets it. A limited one creates sites only in its own regions.
func TestSiteOwnerAndRegion(t *testing.T) {
	const create, update = "inventory:sites:create", "inventory:sites:update"
	region, site, own, other := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	ids := func(id uuid.UUID) map[uuid.UUID]struct{} { return map[uuid.UUID]struct{}{id: {}} }
	label := map[string]struct{}{"x": {}}
	scope := auth.Scope{RegionIDs: ids(region), SiteIDs: ids(site), OrganizationIDs: ids(own), Enclaves: label, Classifications: label}
	limited := auth.Principal{Capabilities: []string{create, update}, Scopes: map[string]auth.Scope{create: scope, update: scope}}
	mixed := auth.Principal{Capabilities: []string{"*", update}, Scopes: map[string]auth.Scope{"*": auth.GlobalScope(), update: scope}}
	unlimited := auth.Principal{Capabilities: []string{"*"}}
	post := func(region uuid.UUID, more string) string {
		return `{"region_id":"` + region.String() + `","name":"S","code":"S","enclave":"x","classification":"x"` + more + `}`
	}
	owner := func(id uuid.UUID) string { return `"organization_id":"` + id.String() + `"` }
	for _, tc := range []struct {
		name, method string
		p            auth.Principal
		stored       *uuid.UUID
		body         string
		want         int
	}{
		{"create in own region", "POST", limited, nil, post(region, ""), 201},
		{"create, no owner sent as null", "POST", limited, nil, post(region, `,"organization_id":null`), 201},
		{"create in another region", "POST", limited, nil, post(uuid.New(), ""), 403},
		{"create for own organization", "POST", limited, nil, post(region, ","+owner(own)), 403},
		{"create for another organization", "POST", limited, nil, post(region, ","+owner(other)), 403},
		{"create, unlimited", "POST", unlimited, nil, post(uuid.New(), ","+owner(other)), 201},
		{"give away", "PATCH", limited, &own, `{` + owner(other) + `}`, 403},
		{"take", "PATCH", limited, &other, `{` + owner(own) + `}`, 403},
		{"take one without owner", "PATCH", limited, nil, `{` + owner(own) + `}`, 403},
		{"clear", "PATCH", limited, &own, `{"organization_id":null,"name":"n"}`, 403},
		{"same owner", "PATCH", limited, &own, `{` + owner(own) + `,"name":"n"}`, 200},
		{"still no owner", "PATCH", limited, nil, `{"organization_id":null,"name":"n"}`, 200},
		{"owner not sent", "PATCH", limited, &own, `{"name":"n"}`, 200},
		{"change, unlimited", "PATCH", unlimited, &own, `{` + owner(other) + `}`, 200},
		{"change, unlimited with a narrower role", "PATCH", mixed, &own, `{` + owner(other) + `}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := &fakeQuerier{owner: tc.stored}
			path := "/sites"
			if tc.method == "PATCH" {
				path += "/" + site.String()
			}
			req := httptest.NewRequest(tc.method, path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			mountWith(q).ServeHTTP(rec, req.WithContext(auth.WithPrincipal(req.Context(), tc.p)))
			if rec.Code != tc.want || q.writes != (tc.want < 300) {
				t.Fatalf("%d %s, written %v; want %d", rec.Code, rec.Body, q.writes, tc.want)
			}
			// An unchanged owner is not written: that could undo a change made meanwhile.
			if tc.method == "PATCH" && q.writes && q.setsOwner != strings.HasPrefix(tc.name, "change") {
				t.Errorf("writes the owner = %v", q.setsOwner)
			}
		})
	}
}

// The row shows the old and the new owner, and only when it changed.
func TestUpdate_AuditsOwner(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	set := func(id string) string { return `{"organization_id":` + id + `,"name":"n"}` }
	quoted := func(id uuid.UUID) string { return `"` + id.String() + `"` }
	for name, tc := range map[string]struct {
		stored *uuid.UUID
		body   string
		diff   string
	}{
		"changed":   {&a, set(quoted(b)), `{"organization_id":{"new":` + quoted(b) + `,"old":` + quoted(a) + `}}`},
		"cleared":   {&a, set("null"), `{"organization_id":{"new":null,"old":` + quoted(a) + `}}`},
		"first one": {nil, set(quoted(b)), `{"organization_id":{"new":` + quoted(b) + `,"old":null}}`},
		"same":      {&a, set(quoted(a)), ``},
		"not sent":  {&a, `{"name":"n"}`, ``},
	} {
		q := &fakeQuerier{owner: tc.stored}
		r := chi.NewRouter()
		(&Handler{Q: q, Audit: q}).Mount(r)
		req := httptest.NewRequest("PATCH", "/sites/"+uuid.NewString(), strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req.WithContext(auth.WithPrincipal(req.Context(), auth.Principal{Capabilities: []string{"*"}})))
		if rec.Code != 200 || len(q.diffs) != 1 || q.diffs[0] != tc.diff {
			t.Errorf("%s: %d %s, diffs %q; want %q", name, rec.Code, rec.Body, q.diffs, tc.diff)
		}
	}
	q := &fakeQuerier{noSite: true}
	req := httptest.NewRequest("PATCH", "/sites/"+uuid.NewString(), strings.NewReader(set(quoted(b))))
	rec := httptest.NewRecorder()
	mountWith(q).ServeHTTP(rec, req.WithContext(auth.WithPrincipal(req.Context(), auth.Principal{Capabilities: []string{"*"}})))
	if rec.Code != 404 || q.writes {
		t.Errorf("missing site: %d %s, written %v", rec.Code, rec.Body, q.writes)
	}
}
