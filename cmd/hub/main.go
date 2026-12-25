// Command hub 是组件的入口。
//
// 端口约定（绝不写死）：
//
//	--port 0（默认）= 让系统挑一个空闲端口，起好后在 stdout 打一行 "HUB_PORT=xxxxx"
//	--port 8787     = 指定端口（调试时用），被占则报错退出
//
// 宿主拿到端口后，用 http://127.0.0.1:<port> 调 /api/* 和 /v1/* 即可。
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"walingo-ai-hub/adapters"
	"walingo-ai-hub/api"
	"walingo-ai-hub/core"
)

func main() {
	port := flag.Int("port", 0, "监听端口；0=系统自动分配（推荐）")
	dataDir := flag.String("data", "", "数据目录（默认 <exe目录>/data）；兼容旧桥传的 state 文件路径")
	apiToken := flag.String("api-token", "", "可选：设置后 /api/* 与 /v1/* 需要 Authorization: Bearer <token>（也读 HUB_API_TOKEN）")
	// 兼容旧 doubao2api.exe 的调用方式（宿主 bridge-manager 一直这么传）：
	//   doubao2api.exe -port 10086 -doubao-dir <userData> -data <userData>/bridge-state.json
	// Go 的 flag 单横线/双横线等价，所以 -port 天然兼容；这里只需吃掉 -doubao-dir。
	flag.String("doubao-dir", "", "兼容旧豆包桥参数（忽略：各适配器自己定位客户端数据目录）")
	flag.Parse()

	// 旧桥的 -data 是**状态文件完整路径**；统一转成目录（main 内部再拼 bridge-state.json）
	if strings.HasSuffix(strings.ToLower(*dataDir), ".json") {
		*dataDir = filepath.Dir(*dataDir)
	}

	base := selfDir()
	if *dataDir == "" {
		*dataDir = filepath.Join(base, "data")
	}
	token := strings.TrimSpace(*apiToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("HUB_API_TOKEN"))
	}

	// 同一个 --data 目录只允许一个 hub 进程；防止 double-spawn 互相覆盖 bridge-state / 设置。
	lock, err := acquireInstanceLock(*dataDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "instance lock: %v\n", err)
		os.Exit(1)
	}
	defer lock.Release()

	reg := core.NewRegistry()

	// 豆包：**原生 Go，零子进程**。协议/DPAPI Cookie 解密/多账号池全部来自 doubaolib
	// （原 doubao2api 源码 58 个 go 文件已复制进本仓库）。不再 spawn doubao2api.exe。
	// 状态文件：宿主传 --data <userData> 时对齐 bridge-state.json；独立使用落 <exe>/data/。
	reg.Register(adapters.NewDoubaoNative(filepath.Join(*dataDir, "bridge-state.json"), ""))

	// Loomy：纯 Go 实现协议（读 C:\Users\Public\Loomy\*\userData\auth-session.json），
	// 不 spawn 任何进程、不依赖 Python。已验证能真实对话。
	reg.Register(adapters.NewLoomy(filepath.Join(*dataDir, "loomy")))

	// 搭子：纯 Go 实现协议（解本机 auth.json 的 AES-GCM Cookie → 换 token → 网关转发）。
	reg.Register(adapters.NewDumate(*dataDir))

	// WorkBuddy：本机没有可读的登录态，只能走客户端浏览器授权。
	// WorkBuddy：向客户端索取 atRestSecretKey 解开加密信封读登录态（纯 Go）。
	reg.Register(adapters.NewWorkBuddy(*dataDir))

	// Trae：纯 Go，读本机 Trae 登录态（DSH 插件账号池 .dsh/.trae-auth.cn.json 主源 +
	// 桌面 storage.json 的 iCubeAuthInfo 解密备源）。目录/对话(agent-v3 GCM)/用量/签到。
	// 当前仅国内版（CN）；企业版/国际版/生图暂缓。
	reg.Register(adapters.NewTrae(*dataDir))

	scan := core.NewScan(reg)

	exit := make(chan struct{})
	shutdown := func() {
		select {
		case <-exit:
		default:
			close(exit)
		}
	}
	// 读回用户排的桥顺序
	if b, err := os.ReadFile(filepath.Join(*dataDir, "bridge-order.json")); err == nil {
		var doc struct {
			Order []string `json:"order"`
		}
		if json.Unmarshal(b, &doc) == nil && len(doc.Order) > 0 {
			reg.SetOrder(doc.Order)
		}
	}
	handler := api.Server(reg, scan, shutdown, *dataDir)
	if token != "" {
		handler = requireAPIToken(handler, token)
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		fmt.Fprintf(os.Stderr, "listen failed: %v\n", err)
		os.Exit(1)
	}
	actual := ln.Addr().(*net.TCPAddr).Port

	// 宿主读这两行拿端口 —— 契约的一部分，别改格式。
	fmt.Printf("HUB_PORT=%d\n", actual)
	fmt.Printf("HUB_URL=http://127.0.0.1:%d\n", actual)
	os.Stdout.Sync()

	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "serve error: %v\n", err)
		}
	}()

	/* 开机自动读取已配置桥的登录态（2026-12-15 用户反馈：每次开软件 AI 都未就绪、要手动点重新登录）。
	   根因：原来启动只 Register、不 Start，宿主也不调 /api/scan/start ⇒ 四桥全 loggedIn=false。
	   端口就绪后**并发** start 全部桥，每桥独立 60s 超时；各桥 Start 自己读本机登录态、幂等、失败不影响别的桥。
	   （以前是一个 for 循环共用 60s ctx：一个慢桥会拖垮后面所有桥。） */
	go func() {
		var wg sync.WaitGroup
		for _, b := range reg.Bridges() {
			id, _ := b["id"].(string)
			if id == "" {
				continue
			}
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				bootCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				if err := reg.Start(bootCtx, id); err != nil {
					fmt.Fprintf(os.Stderr, "auto-start %s failed: %v\n", id, err)
				}
			}(id)
		}
		wg.Wait()
	}()

	// 等退出：信号 / /api/shutdown / 宿主进程消失（看门狗）
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	go watchParent(shutdown)

	select {
	case <-sig:
	case <-exit:
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	scan.Stop()
	// 给「扫描窗口里正在 spawn 的桥」一点时间收尾：Stop 与 Start 抢同一把锁时，
	// Stop 可能先拿到锁看到 cmd==nil 就返回，随后 Start 才把进程拉起来 ⇒ 孤儿。
	time.Sleep(250 * time.Millisecond)
	reg.Shutdown()
	// 兜底再清一次：覆盖上面那个竞态窗口里刚起来的进程
	time.Sleep(350 * time.Millisecond)
	reg.Shutdown()
	_ = srv.Shutdown(ctx)
	fmt.Println("HUB_STOPPED")
}

// requireAPIToken 保护 /api/* 与 /v1/*；静态 UI 和 /health 保持可访问。
// Web UI 可以用 /?token=<token> 打开一次，前端会把 token 记进 localStorage 并清掉 URL。
func requireAPIToken(h http.Handler, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/v1/") {
			got := ""
			if a := strings.TrimSpace(r.Header.Get("Authorization")); len(a) >= 7 && strings.EqualFold(a[:7], "bearer ") {
				got = strings.TrimSpace(a[7:])
			}
			if got == "" {
				got = strings.TrimSpace(r.Header.Get("X-Hub-Token"))
			}
			if subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte("{\"error\":{\"message\":\"unauthorized\",\"type\":\"authentication_error\"}}\n"))
				return
			}
		}
		h.ServeHTTP(w, r)
	})
}

// selfDir 返回可执行文件所在目录（bridges/ 就在它旁边）。
func selfDir() string {
	exe, err := os.Executable()
	if err != nil {
		wd, _ := os.Getwd()
		return wd
	}
	return filepath.Dir(exe)
}
