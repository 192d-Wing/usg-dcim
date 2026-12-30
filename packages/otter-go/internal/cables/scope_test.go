package cables

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
	"github.com/usg-dcim/packages/otter-go/internal/auth/authtest"
)

// scopedFakeQ records whether anything was written.
type scopedFakeQ struct {
	fakeMutQ
	written bool
}

func (f *scopedFakeQ) CreateCable(ctx context.Context, a dbq.CreateCableParams) (dbq.Cable, error) {
	f.written = true
	return f.fakeMutQ.CreateCable(ctx, a)
}
func (f *scopedFakeQ) UpdateCable(ctx context.Context, a dbq.UpdateCableParams) (dbq.Cable, error) {
	f.written = true
	return f.fakeMutQ.UpdateCable(ctx, a)
}
func (f *scopedFakeQ) DeleteCable(ctx context.Context, id uuid.UUID) error {
	f.written = true
	return f.fakeMutQ.DeleteCable(ctx, id)
}

// A caller limited to one site: near1 and near2 are there, far is not.
func TestCableScope(t *testing.T) {
	site, foreign := uuid.New(), uuid.New()
	near1, near2, far := uuid.New(), uuid.New(), uuid.New()
	port, id := "1", uuid.New()
	inside := dbq.Cable{ID: id, SiteID: site, AAssetID: near1, APort: &port, BAssetID: near2}
	across := dbq.Cable{ID: id, SiteID: site, AAssetID: near1, APort: &port, BAssetID: far}
	ends := func(a, b uuid.UUID) string { return fmt.Sprintf(`{"a_asset_id":%q,"b_asset_id":%q}`, a, b) }
	for _, tc := range []struct {
		name, method string
		cable        dbq.Cable
		body         string
		ok           bool
	}{
		{"create inside", "POST", inside, ends(near1, near2), true},
		{"create to far", "POST", inside, ends(near1, far), false},
		{"create from far", "POST", inside, ends(far, near1), false},
		{"new b-end far", "PATCH", inside, `{"b_asset_id":"` + far.String() + `"}`, false},
		{"b-end back inside", "PATCH", across, `{"b_asset_id":"` + near2.String() + `"}`, true},
		{"port of the far end", "PATCH", across, `{"b_port":"2"}`, false},
		{"own port, far end stays", "PATCH", across, `{"a_port":"2"}`, false},
		{"own port cleared", "PATCH", across, `{"a_port":null}`, false},
		{"nothing moved", "PATCH", across, fmt.Sprintf(`{"a_asset_id":%q,"a_port":"1","b_asset_id":%q,"b_port":null,"label":"x"}`, near1, far), true},
		{"empty port sent as null", "PATCH", dbq.Cable{ID: id, SiteID: site, AAssetID: near1, APort: new(string), BAssetID: far}, `{"a_port":null,"label":"x"}`, true},
		{"delete inside", "DELETE", inside, "", true},
		{"delete foreign", "DELETE", dbq.Cable{ID: id, SiteID: foreign, AAssetID: far, BAssetID: near1}, "", false},
	} {
		f := &scopedFakeQ{fakeMutQ: fakeMutQ{cable: tc.cable,
			assetsBySiteID: map[uuid.UUID]uuid.UUID{near1: site, near2: site, far: foreign}}}
		p := authtest.PrincipalWithScopes([]string{"inventory:cables:*"},
			map[string]auth.Scope{"inventory:cables:*": {SiteIDs: map[uuid.UUID]struct{}{site: {}}}})
		path := "/cables/" + id.String()
		if tc.method == "POST" {
			path = "/cables"
		}
		rec := authtest.ServeRequest(mountQ(f), p, tc.method, path, strings.NewReader(tc.body))
		if (rec.Code == http.StatusForbidden) == tc.ok || rec.Code >= 500 || f.written != tc.ok {
			t.Errorf("%s: got %d %s, written = %v, want allowed = %v", tc.name, rec.Code, rec.Body, f.written, tc.ok)
		}
	}
}
