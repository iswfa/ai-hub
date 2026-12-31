package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 模拟上游按时间倒序、不给 total、需要多页才能覆盖近 30 天的积分流水。
func TestDumatePointsPaginationCoversFullWindow(t *testing.T) {
	now := time.Now()
	// 每天生成 4 条 usage + 1 条 charge，共 30 天 → 120 条 usage + 30 条 charge（usage 需翻页）
	usageRows, chargeRows := []map[string]any{}, []map[string]any{}
	for day := 0; day < 30; day++ {
		ts := now.AddDate(0, 0, -day).Unix()
		for j := 0; j < 4; j++ {
			usageRows = append(usageRows, map[string]any{
				"createdAt": ts - int64(j), "pointsChange": -1.5, "skillAPICode": "chat",
			})
		}
		chargeRows = append(chargeRows, map[string]any{
			"createdAt": ts, "pointsChange": 100, "changeType": "每日签到",
		})
	}
	pagesRequested := map[string]int{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := strconv.Atoi(r.URL.Query().Get("page"))
		lim, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		switch {
		case strings.Contains(r.URL.Path, "quota_overview"):
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "result": map[string]any{
				"totalPoints": 1000, "usedPoints": 200,
			}})
		case strings.Contains(r.URL.Path, "records/usage"), strings.Contains(r.URL.Path, "records/charge"):
			kind := "usage"
			all := usageRows
			if strings.Contains(r.URL.Path, "records/charge") {
				kind, all = "charge", chargeRows
			}
			pagesRequested[kind]++
			start := (p - 1) * lim
			end := start + lim
			if start > len(all) {
				start = len(all)
			}
			if end > len(all) {
				end = len(all)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "result": map[string]any{"list": all[start:end]}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := dumateWebHosts
	dumateWebHosts = []string{srv.URL}
	defer func() { dumateWebHosts = old }()

	d := NewDumate(t.TempDir())
	d.accounts = []dumatePoolEntry{{name: "测试号", cookie: "test-cookie"}}
	d.cookie = "test-cookie"

	// 默认自动翻页：应覆盖全部 30 天（150 条）
	res, err := d.PointsAccount(context.Background(), "测试号#0", PointsQuery{})
	if err != nil {
		t.Fatal(err)
	}
	records, _ := res["records"].([]map[string]any)
	if len(records) != 150 {
		t.Fatalf("want 150 records across 30 days, got %d (pages=%v complete=%v)", len(records), pagesRequested, res["complete"])
	}
	if res["total"] != 150 || res["complete"] != true {
		t.Fatalf("total/complete wrong: %v", res)
	}
	days := map[string]bool{}
	for _, rec := range records {
		days[rec["time"].(string)[:10]] = true
	}
	if len(days) < 29 {
		t.Fatalf("date coverage too short: %d days", len(days))
	}
	if pagesRequested["usage"] < 2 {
		t.Fatalf("expected multi-page usage fetch, got %d", pagesRequested["usage"])
	}

	// 显式指定 page=1&limit=20：只取单页
	pagesRequested["usage"] = 0
	pagesRequested["charge"] = 0
	res2, err := d.PointsAccount(context.Background(), "测试号#0", PointsQuery{Page: 1, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	rec2, _ := res2["records"].([]map[string]any)
	if len(rec2) != 40 || pagesRequested["usage"] != 1 {
		t.Fatalf("explicit page should fetch only 1 page: got %d rows, usage pages=%d", len(rec2), pagesRequested["usage"])
	}
	_ = fmt.Sprint
}
