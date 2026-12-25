package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInstanceLock(t *testing.T) {
	dir := t.TempDir()
	l1, err := acquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	l2, err := acquireInstanceLock(dir)
	if err == nil {
		l2.Release()
		l1.Release()
		t.Fatal("second lock for same data dir should fail")
	}
	l1.Release()
	l3, err := acquireInstanceLock(dir)
	if err != nil {
		t.Fatalf("reacquire after release: %v", err)
	}
	l3.Release()
}

func TestRequireAPIToken(t *testing.T) {
	h := requireAPIToken(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), "tok-123")
	cases := []struct {
		path, auth, xhub string
		want             int
	}{
		{"/health", "", "", 200},
		{"/", "", "", 200},
		{"/api/bridges", "", "", 401},
		{"/api/bridges", "Bearer tok-123", "", 200},
		{"/api/bridges", "Bearer wrong", "", 401},
		{"/v1/models", "", "tok-123", 200},
		{"/v1/models", "", "wrong", 401},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodGet, c.path, nil)
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		if c.xhub != "" {
			req.Header.Set("X-Hub-Token", c.xhub)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Fatalf("%s auth=%q xhub=%q => %d, want %d", c.path, c.auth, c.xhub, rec.Code, c.want)
		}
	}
}
