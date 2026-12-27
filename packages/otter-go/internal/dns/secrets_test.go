package dns

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fernet/fernet-go"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
	"github.com/usg-dcim/packages/otter-go/internal/auth"
)

func testSecrets(t *testing.T) auth.FernetConfig {
	t.Helper()
	var k fernet.Key
	if err := k.Generate(); err != nil {
		t.Fatal(err)
	}
	return auth.FernetConfig{Keys: []*fernet.Key{&k}}
}

// keyStoreQ remembers the keys the handlers create.
type keyStoreQ struct {
	fakeQ
	keys []dbq.DnsKey
}

func (q *keyStoreQ) GetDnsZone(_ context.Context, id uuid.UUID) (dbq.DnsZone, error) {
	return dbq.DnsZone{ID: id, Name: "z.example.", Signed: len(q.keys) > 0}, nil
}
func (q *keyStoreQ) ListDnsKeysByZone(context.Context, uuid.UUID) ([]dbq.DnsKey, error) {
	return q.keys, nil
}
func (q *keyStoreQ) ListActiveDnsKeysForZoneAndRole(_ context.Context, a dbq.ListActiveDnsKeysForZoneAndRoleParams) ([]dbq.DnsKey, error) {
	var out []dbq.DnsKey
	for _, k := range q.keys {
		if k.Role == a.Role {
			out = append(out, k)
		}
	}
	return out, nil
}
func (q *keyStoreQ) CreateDnsKey(_ context.Context, a dbq.CreateDnsKeyParams) (dbq.DnsKey, error) {
	k := dbq.DnsKey{ID: uuid.New(), ZoneID: a.ZoneID, Role: a.Role, Algorithm: a.Algorithm,
		PrivatePem: a.PrivatePem, PublicKeyB64: a.PublicKeyB64, KeyTag: a.KeyTag}
	q.keys = append(q.keys, k)
	return k, nil
}

func (q *keyStoreQ) post(s auth.FernetConfig, zoneID uuid.UUID, path string) int {
	r := chi.NewRouter()
	(&Handler{Q: q, Secrets: s}).Mount(r)
	req := httptest.NewRequest("POST", "/dns/zones/"+zoneID.String()+path, nil)
	req = req.WithContext(auth.WithPrincipal(req.Context(), auth.Principal{Capabilities: []string{"*"}}))
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec.Code
}

// signedZone enables DNSSEC on a zone and rotates its ZSK once.
func signedZone(t *testing.T, secrets auth.FernetConfig) (*keyStoreQ, uuid.UUID) {
	t.Helper()
	q, zoneID := &keyStoreQ{}, uuid.New()
	for _, path := range []string{"/enable-dnssec", "/rotate-key/zsk"} {
		if code := q.post(secrets, zoneID, path); code != http.StatusOK {
			t.Fatalf("%s: got %d", path, code)
		}
	}
	if len(q.keys) != 3 {
		t.Fatalf("%d keys, want ksk + 2 zsk", len(q.keys))
	}
	return q, zoneID
}

func TestPrivateKeysAreStoredEncrypted(t *testing.T) {
	secrets := testSecrets(t)
	q, _ := signedZone(t, secrets)
	for _, k := range q.keys {
		if strings.Contains(k.PrivatePem, "PRIVATE KEY") || !secrets.Current(k.PrivatePem) {
			t.Errorf("%s stored as %.20q", k.Role, k.PrivatePem)
		}
	}
}

// A process with no secret, or another one, must not add a key the
// others can't read or that sits in plaintext.
func TestRotationNeedsTheCurrentSecret(t *testing.T) {
	q, zoneID := signedZone(t, testSecrets(t))
	for name, s := range map[string]auth.FernetConfig{"no secret": {}, "other secret": testSecrets(t)} {
		if code := q.post(s, zoneID, "/rotate-key/zsk"); code != http.StatusInternalServerError || len(q.keys) != 3 {
			t.Errorf("%s: got %d with %d keys", name, code, len(q.keys))
		}
	}
}

func TestBundleDecryptsPrivateKeys(t *testing.T) {
	secrets := testSecrets(t)
	q, zoneID := signedZone(t, secrets)
	zones := []dbq.DnsZone{{ID: zoneID, Name: "z.example.", Signed: true}}
	out, err := loadDnssecArtifacts(context.Background(), &dnssecFakeQ{keys: q.keys}, zones, secrets)
	if err != nil {
		t.Fatal(err)
	}
	private := 0
	for name, body := range out.KeyFiles {
		if strings.HasSuffix(name, ".private") && strings.Contains(body, "PrivateKey: ") {
			private++
		}
	}
	if private == 0 {
		t.Errorf("no private key files: %v", out.KeyFiles)
	}
	if _, err := loadDnssecArtifacts(context.Background(), &dnssecFakeQ{keys: q.keys}, zones, auth.FernetConfig{}); err == nil {
		t.Error("encrypted keys rendered without the secret")
	}
}
