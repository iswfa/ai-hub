package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestTraeStressConcurrentChat 并发压测：v5 对话路径应无共享状态竞态（配合 -race 跑）。
func TestTraeStressConcurrentChat(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != traeV5Path {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: output_text_delta\ndata: {\"delta\":\"收到\"}\n\n"+
			"event: request_completion\ndata: {\"status\":\"completed\",\"finish_reason\":\"stop\"}\n\n")
	}))
	defer srv.Close()
	oldCN := traeCN
	traeCN.chat = srv.URL
	t.Cleanup(func() { traeCN = oldCN })

	tr := NewTrae(t.TempDir())
	tr.ident = traeIdentity{DeviceID: "dev-1", MachineID: "machine-1", Platform: "win32"}
	tr.creds = []*traeCredential{{
		AccessToken: "tok", UserID: "u1", AccountName: "U1", Edition: "cn",
		ExpiresAtMs: time.Now().Add(24 * time.Hour).UnixMilli(),
	}}
	const n = 100
	var wg sync.WaitGroup
	errs := make(chan error, n)
	start := time.Now()
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := tr.Chat(context.Background(), ChatRequest{
				Model:    "deepseek-v4.1-flash",
				Messages: []map[string]any{{"role": "user", "content": "hi"}},
			})
			if err != nil {
				errs <- err
				return
			}
			if !strings.Contains(string(out), "收到") {
				errs <- fmt.Errorf("unexpected output: %s", out)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent chat error: %v", err)
	}
	t.Logf("%d concurrent v5 chats finished in %v", n, time.Since(start))
}

// TestTraeStressSingleFlightRefresh 并发刷新同一个过期账号，ExchangeToken 只应打一次。
func TestTraeStressSingleFlightRefresh(t *testing.T) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != traeLegacyExchangePath {
			http.NotFound(w, r)
			return
		}
		atomic.AddInt32(&calls, 1)
		time.Sleep(20 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{"Result": map[string]any{
			"Token": "new-token", "TokenExpireAt": time.Now().Add(time.Hour).UnixMilli(),
		}})
	}))
	defer srv.Close()

	tr := NewTrae(t.TempDir())
	tr.creds = []*traeCredential{{
		AccessToken: "old", RefreshToken: "r", UserID: "u1", Edition: "cn", Host: srv.URL,
		ExpiresAtMs: time.Now().Add(-time.Hour).UnixMilli(),
	}}
	const n = 50
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = tr.refreshCredentialSeen(context.Background(), 0, "old")
		}()
	}
	wg.Wait()
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("refresh called %d times, want 1", got)
	}
	tr.mu.RLock()
	tok := tr.creds[0].AccessToken
	tr.mu.RUnlock()
	if tok != "new-token" {
		t.Fatalf("token not updated: %q", tok)
	}
}
