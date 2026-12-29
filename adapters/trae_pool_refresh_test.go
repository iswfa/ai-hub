package adapters

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"
)

func TestTraeMergeCredentialListsAndPool(t *testing.T) {
	a := &traeCredential{AccessToken: "a", RefreshToken: "r1", UserID: "u1", ExpiresAtMs: 100, AccountName: "A"}
	b := &traeCredential{AccessToken: "b", RefreshToken: "", UserID: "u1", ExpiresAtMs: 200, AccountName: "A2"}
	got := traeMergeCredentialLists([]*traeCredential{a}, []*traeCredential{b})
	if len(got) != 1 || got[0].AccessToken != "b" || got[0].RefreshToken != "r1" || got[0].AccountName != "A2" {
		t.Fatalf("merge wrong: %+v", got[0])
	}
	// 不同账号保留
	c := &traeCredential{AccessToken: "c", UserID: "u2"}
	got = traeMergeCredentialLists(got, []*traeCredential{c})
	if len(got) != 2 {
		t.Fatalf("should keep 2 accounts: %+v", got)
	}

	dir := t.TempDir()
	tr := NewTrae(dir)
	tr.creds = got
	tr.saveOwnPool(got)
	loaded := tr.loadOwnPool()
	if len(loaded) != 2 || loaded[0].AccessToken != "b" || loaded[0].RefreshToken != "r1" {
		t.Fatalf("pool roundtrip wrong: %+v", loaded)
	}
	if _, err := os.Stat(tr.ownPoolPath()); err != nil {
		t.Fatal(err)
	}
}

func TestTraeRefreshLegacyContract(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != traeLegacyExchangePath {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["ClientID"] != "ono9krqynydwx5" || body["RefreshToken"] != "r-old" || body["ClientSecret"] != "-" {
			t.Errorf("legacy body wrong: %v", body)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Result": map[string]any{
			"Token": "new-token", "TokenExpireAt": time.Now().Add(time.Hour).UnixMilli(),
			"RefreshToken": "new-refresh", "RefreshExpireAt": time.Now().Add(48 * time.Hour).UnixMilli(),
		}})
	}))
	defer srv.Close()
	tr := NewTrae(t.TempDir())
	tr.creds = []*traeCredential{{
		AccessToken: "old-token", RefreshToken: "r-old", UserID: "u", Edition: "cn", Host: srv.URL,
		ExpiresAtMs: time.Now().Add(-time.Minute).UnixMilli(),
	}}
	if err := tr.refreshCredential(context.Background(), 0); err != nil {
		t.Fatalf("refresh failed: %v", err)
	}
	c := tr.creds[0]
	if c.AccessToken != "new-token" || c.RefreshToken != "new-refresh" || c.ExpiresAtMs <= time.Now().UnixMilli() {
		t.Fatalf("credential not updated: %+v", c)
	}
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
	if _, err := os.Stat(tr.ownPoolPath()); err != nil {
		t.Fatalf("refreshed pool not persisted: %v", err)
	}
}

func TestTraeRefreshCurrentContractDeviceProof(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	priv := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	var gotPath string
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&got)
		if r.URL.Path != "/trae/api/v3/oauth/ExchangeToken" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Result": map[string]any{
			"Token": "fresh-token", "TokenExpireAt": time.Now().Add(time.Hour).UnixMilli(),
		}})
	}))
	defer srv.Close()
	tr := NewTrae(t.TempDir())
	tr.ident = traeIdentity{DeviceID: "dev-1", MachineID: "machine-1", DeviceKeyPrivatePEM: priv, DeviceKeyPublicPEM: "PUBKEY"}
	tr.creds = []*traeCredential{{AccessToken: "old", RefreshToken: "r-cur", UserID: "u", Edition: "cn", Host: srv.URL}}
	if err := tr.refreshCredential(context.Background(), 0); err != nil {
		t.Fatalf("refresh failed: %v", err)
	}
	if gotPath != "/trae/api/v3/oauth/ExchangeToken" {
		t.Fatalf("current contract path not used: %q", gotPath)
	}
	proof, _ := got["DeviceProof"].(map[string]any)
	if proof == nil || proof["Signature"] == "" || proof["Nonce"] == "" {
		t.Fatalf("DeviceProof missing: %v", got)
	}
	info, _ := got["DeviceInfo"].(map[string]any)
	if info == nil || info["PlatformCode"] != "IDE_PC" || info["DeviceID"] != "dev-1" {
		t.Fatalf("DeviceInfo wrong: %v", info)
	}
	if got["ClientID"] != "ono9krqynydwx5" || got["RefreshToken"] != "r-cur" {
		t.Fatalf("body wrong: %v", got)
	}
	if tr.creds[0].AccessToken != "fresh-token" {
		t.Fatalf("token not updated: %+v", tr.creds[0])
	}
}

func TestTraeSetActiveAccount(t *testing.T) {
	tr := NewTrae(t.TempDir())
	tr.creds = []*traeCredential{{UserID: "a", AccountName: "Alpha"}, {UserID: "b", AccountName: "Beta"}}
	if err := tr.SetActiveAccount("trae-1"); err != nil || tr.pickIdx != 1 {
		t.Fatalf("switch by id failed: %v pick=%d", err, tr.pickIdx)
	}
	if err := tr.SetActiveAccount("Alpha"); err != nil || tr.pickIdx != 0 {
		t.Fatalf("switch by name failed: %v pick=%d", err, tr.pickIdx)
	}
	if err := tr.SetActiveAccount("nope"); err == nil {
		t.Fatalf("unknown account should fail")
	}
}
