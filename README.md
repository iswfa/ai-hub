# AI-HUB · 本机 AI 桥接组件

> 把用户**自己的** AI 账号（豆包 / 讯飞 Loomy / 百度搭子 / WorkBuddy …）的额度，
> 统一成一个 OpenAI 兼容接口。数据全在本机，不经过任何第三方中转服务器。

**🎁 [通过我的邀请链接下载注册 WorkBuddy 即可获取 2000 积分](https://www.workbuddy.cn/events/invite?inviteCode=ixzv7812t3)**

**🎁 用 Dumate 走我的专属链接，咱俩各领 2000 积分，我的邀请码是：`6FBJD8V`**

**👤 李星星 · 抖音 `103991452` · [dabangui.com](https://dabangui.com)**
**需要定制 AI 桌面应用 / 桥接集成？欢迎联系。**

---

**它不是成品软件**：不带安装包、不带业务 UI。它是个组件——任何宿主（WaLingo、Go+WebView2 应用）
拉起它，自己画界面，调它的 HTTP 接口即可。拿去需要二次对接和开发。

**自托管边界**：只读取本机已登录的客户端凭据、直连官方接口，不绕过鉴权、不回传凭据、不提供任何共享池。
使用者需自行遵守各上游服务的用户协议；作者不对账号状态或服务条款后果承担责任。

本地 AI 桥组件：把用户**自己的** AI 账号（豆包 / 讯飞 Loomy / 百度搭子 / WorkBuddy …）的额度，
统一成一个 OpenAI 兼容接口。数据全在本机，不经过任何服务器。

**它不是成品软件**：不带安装包、不带业务 UI。它是个组件——任何宿主（WaLingo、Go+WebView2 应用）
拉起它，自己画界面，调它的 HTTP 接口即可。

## 最近更新（2026-12-30 · 第二批）

- **通用 OpenAI 源能力发现**：`GET {base}/models` 兼容 `data` 数组与 `models` 映射两种格式，解析窗口/输出上限/名称/模态等常见字段别名；上游未给的窗口为 0（显示「未知」，不猜、不硬编码档位）；`/v1/models` 透出 `capabilitySource` = `upstream` / `catalog` / `manual` / `unknown`。新增 `POST /api/sources/discover`（按 BaseURL+Key 拉取真实清单，不落盘、不回显 Key）与 `POST /api/sources/{id}/models`（刷新已保存源的真实清单）。
- **OpenAI 源与桥接口对齐**：无假账号池、统一 `settings`/`stats`/`quota`、透传 `contextBudget` 与 `enabled`；审计补漏——本机桥 `capabilitySource`、source id 防撞本机桥、`enabledSources` 别名子路由。
- **OpenAI 源推理档位**：`effort.supported_levels` 解析并透出 `reasoningLevels` / `reasoning`；`defaultThinkingEfforts` 配置/透传/默认应用（与 WorkBuddy 一致，调用方未传时用默认档）。

## 最近更新（2026-12-29）

- **媒体输入统一接口（宿主接入标准，`E:\walingo\docs\Hub媒体接口统一要求.md` 的 hub 侧实现）**：
  宿主仍用 OpenAI 多模态 messages（`image_url` / `file`，可出现在任意消息），hub 统一收集、校验、
  按桥翻译并返回 `media` 回执。新增：`/v1/models` 每模型 `media` 能力对象 + 由能力推导的
  `inputModalities`；`x-request-id` 与响应顶层 `media`；稳定错误码；结构化媒体日志；
  `media_policy:"strict"`。各桥真实能力（不能实测的一律声明不支持）：
  - 豆包：识图模型支持图片（6 张 / 单张 24MB，历史图由 hub 聚合到本次请求上传）；文件不原生支持，
    文本类在 hub 层抽末尾 6000 字注入，二进制进 `dropped`。
  - 搭子 / WorkBuddy：目录标记可识图的模型支持图片（保守声明 1 张 / 8MB；多张上限未逐项实测）；
    文本类文件走 hub 文本兜底。
  - Loomy：按上游 `/models` 的 `capabilities.vision && input_modalities 含 image` 声明识图
    （实测 GLM-5.3-Flash 可识图、spark-x2.6 纯文本）；图片走 `image_url` + data URL，
    http(s) 图片由 hub 下载转 data URL（客户端上限 10MB）；50 张 / 单张 10MB；
    模型过滤对齐 DSH loomy 插件（只要 `type=chat` + `protocol=openai_chat`、输出含 text、排除 `auto`）；
    `context_length` → `contextWindow`（1M 等真实值），`reasoning_efforts` → 推理档位。
  - Trae（对齐 DSH `dsh-connect-trae` 4.20.6）：
    - **对话主路径改为 agent-v5**（`POST /api/agent/v5/generate`，请求体 AES-256-GCM 密封，
      模板内嵌 `adapters/trae_v5_template.json`；SSE 解析 `output_text_delta`/`reasoning_delta`/
      `request_completion`/`token_usage`/`error`）。从 2026-12-26 起 CN 旧 agent-v3 会直接
      403/4011；只有 v5 端点/模型不存在（404/5900000）才回退 v3（v3 仍补齐 `available_tool_list`
      16 个占位槽、`X-Helios`/`X-Medusa` 与设备指纹头）。
    - **图片**：agent-v3 资源上传（`get_resource_upload_url` → PUT(CRC32) →
      `commit_resource_upload_result`）→ `image_id` 放进 `query` / `user_input.messages`（v5 放
      `input.user_message.messages`）；`multimodal===true` 或 `imageModelIds` 勾选的模型可识图；
      50 张 / 单张 8MB / 单次总 20MB；历史图也上传送达。
    - **登录态完全由 hub 自管（不依赖 DSH 插件）**：凭据来源是 Trae 桌面客户端各 edition 的
      `storage.json`（iCubeAuthInfo 解密）＋ hub 自己的 `<dataDir>/trae-auth-pool.json`
      （0600，保存刷新后的 token 与历史账号；每次读取/启动时与桌面登录合并，同一账号取更新的一份）。
      不再读取 `~/.dsh/.trae-auth.cn.json`。
    - **token 刷新**（照 DSH trae 的 ExchangeToken）：当前契约带设备 RSA 签名 DeviceProof，失败回退
      legacy 契约；access token 到期前 2 分钟自动刷新、聊天 401 时刷新后重试同一账号，结果写入 hub 的
      pool 文件。设备指纹从桌面 `storage.json` 取：`x-machine-id` = `telemetry.machineId`
      （`machineid` 文件兜底）；`x-device-id` = device-center 条目 `iCubeAuthInfo://icube-dc:<id>`
      （其次 `telemetry.devDeviceId`，最后 `sha256(machineId)[:32]`）。**这一步与 DSH 插件一致**；
      此前用 `sha256(machineid)` 当设备号会被上游当异常流量（v5 返回 rate limit）。
    - 账号池失败可换号（最多 6 个账号），并支持宿主手动切号（`SetActiveAccount`，账号 id 形如 `trae-0`）。
    - **账号导入/导出**（与 DSH 插件的账号转移格式互通）：`POST /api/bridges/trae/accounts/export`
      （body `{"ids":["trae-0"]}`，返回 JSON 数组，字段含 `access_token`/`refresh_token`/`uid`/
      `nickname`/`domain`/`expiresAt`/`auth_raw` 等；**含 token，注意保管**）；
      `POST /api/bridges/trae/accounts/import`（接受数组、`{accounts:[...]}` 或 `{text:"<数组>"}`；
      按 userId 合并，只接受 CN 区域记录，其它区域计入 skipped；返回 `imported/skipped/total`）。
    - **目录/上下文修正**：`max_mode=true` 的 Max 档不再被后面的 `chat_v3` 行覆盖
      （`contextBudgetOptions` 恢复 dev/500K/Max）；`mcp_tool_name` 发 `{}`（原来 `[]` 会被网关 400）。
  - **OpenAI 协议 API 源也作为「桥」参与统一契约**：宿主可用 `GET/POST/DELETE /api/openai-sources`
    配置任意 OpenAI 兼容端点（baseUrl + apiKey + 可选静态模型列表/图片能力），每个源会生成
    `openai-<slug>` 桥，像本地桥一样参与 `enabledBridges` 白名单、排序、轮换、总/单桥闸门、
    冷却透出与 `/v1/models`；模型 id 为 `openai-<slug>/<模型>`。配置文件
    `<dataDir>/openai-sources.json`（0600，含 apiKey），**所有接口都不回传 apiKey**，只给 `hasApiKey`；
    上游 429 的 `Retry-After` 会转成该桥的冷却并按统一错误头/字段透出。
  - **通用 OpenAI 源能力发现**（`adapters/openai_compat_meta.go`）：`GET {base}/models` 兼容 `data` 数组与
    `models` 映射两种格式，解析常见字段别名（窗口 `contextWindow`/`context_window`/`context_length`/
    `max_input_tokens`/`max_model_len`/`limit.context`、输出上限、名称、模态与 `supports_vision` 等）。
    上游没给的窗口就是 0（面板显示「未知」，不猜、不硬编码档位）；上游未声明模态时仅按公开模型家族
    识图表给 `image`（不猜窗口），上游一旦声明一律以上游为准。`/v1/models` 透出 `capabilitySource`
    = `upstream` / `catalog` / `manual` / `unknown`；新增 `POST /api/sources/discover`（按 BaseURL+Key
    拉取真实清单，不落盘、不回显 Key）与 `POST /api/sources/{id}/models`（刷新已保存源的真实清单）。
- 媒体接口实现文件：`adapters/media.go`（能力/回执/错误类型）、`adapters/media_caps.go`（各桥能力）、
  `core/media.go`（收集/裁剪/文本兜底）、`core/media_errors.go`、`api/media.go`（错误/回执/日志）。
- **WorkBuddy 自定义安装路径自动发现**（`adapters/workbuddy_findexe.go` +
  `adapters/workbuddy_discover_windows.go`）：原来只查 `LOCALAPPDATA`/`ProgramFiles(x86)` 下的
  标准根目录，装在 `C:\wk\WorkBuddy` 这类自定义位置时找不到 exe。现在 `wbFindExe` 按以下顺序发现：
  1. **`HUB_WORKBUDDY_EXE`** 显式覆盖（原样使用，**不做启动器解析**，保持精确路径语义）；
  2. **运行中的进程**（`WorkBuddy`/`CodeBuddy`/`WorkBuddy-app`/`CodeBuddy-app` 的 `Path`）；
  3. **开始菜单 / 桌面快捷方式**（当前用户+公共的 Start Menu、Desktop 下 `WorkBuddy|CodeBuddy*.lnk` 的 TargetPath）；
  4. **卸载注册表** `DisplayIcon`/`InstallLocation`（HKCU/HKLM 及 HKLM WOW6432Node 的 Uninstall，按名称含 WorkBuddy/CodeBuddy 过滤）；
  5. **App Paths** 注册表（HKCU/HKLM，含 32 位视图）；
  6. 最后退回**标准安装根目录**（`LOCALAPPDATA`/`ProgramFiles`/`ProgramFiles(x86)` 下 `WorkBuddy`/`CodeBuddy`）。
  - **启动器解析**：根目录 `WorkBuddy.exe` 可能只是启动器（`activation-log launch ...`），
    任何来源拿到它都会优先解析同级 `versions/<数值最新>/WorkBuddy-app.exe`，没有 versions 才退回根 exe。
  - **清洗**：去引号、去 `,0` 图标后缀、展开 `%VAR%` 环境变量；InstallLocation 是目录时自动拼 exe 名。
  - **失败降级**：PowerShell 调用带 5 秒超时（`-NoProfile -NonInteractive`、隐藏窗口），
    超时/无权限/COM 不可用/注册表键缺失都静默返回空并继续下一个来源；只读、不启动客户端、不写文件、不扫整盘。
  - **测试开关**：`HUB_WORKBUDDY_NO_SYSTEM_DISCOVERY=1` 关闭系统级发现（进程/快捷方式/注册表），
    让单测完全 hermetic；`HUB_WORKBUDDY_EXE` 仍优先。

## 最近更新（2026-12-26）

- **豆包"退出再登录变多账号"修复**：原导入按 `sessionid` 去重，而 sessionid 每次重登都变，
  导致同一用户被追加成多个假账号。现改为按**稳定用户身份**（`uid_tt`/`uid_tt_ss`/`sec_uid`）去重，
  重登更新原账号（保留 id/显示名/签到进度/用户设置，只换凭据）；并在导入后合并历史遗留重复账号。
  无稳定标识时退回 sessionid（向后兼容）。WaLingo/Nexus 等已接入方升级 hub.exe 后重读即清理。
- **新增 Trae 桥（国内版 CN）**：纯 Go，移植自本机 DSH 插件 `dsh-connect-trae`（MIT）。
  - 凭据源：Trae 桌面端 `storage.json` 的 `iCubeAuthInfo://icube.cloudide` 解密（固定盐 AES-128-CBC）。
    **需客户在 Trae 桌面客户端登录过**（不依赖 DSH 插件账号池）。
  - 目录走 `solo.trae.cn/api/remote/v1/models`（含倍率/促销徽标）；对话走 agent-v3
    `api5-normal.mchost.guru/api/agent/v3/create_agent_task`（请求体 AES-256-GCM 加密 + SSE 解析）；
    用量 `get_session_usage`、签到 `checkin_credits/status|claim`（含 9074 退避/错峰）。
  - 协议核心（目录解析/促销时钟判定/GCM 加密/SSE/签到退避）均为纯函数 + 单测覆盖。
  - **企业版/国际版暂缓**；账号池失败换号（账号级失败冷却换号，最多 3 个）、文生图
    （`tool_text_to_image`→`get_resource_url`→下载，按张扣积分失败不重试）已实现，待真机验证。
  - ⚠️ 免费档有风控：账号被风控时目录/对话会 401，hub 如实报错不重试 hammer。
  - 目录解析适配真实响应 `data.list[].models[]`（`name`/`display_name`/`features`/`context_window_tokens`/
    `reasoning_effort_config`/`multimodal`），实测 39 个模型，带倍率、促销徽标、识图/推理档位。
  - 补齐宿主接入字段：`/api/bridges/trae/accounts` 返回账号名；桥 `message` 显示账号名（不再只写"已就绪"）；
    `SettingsProvider` 提供 `enabledModelIds`/`imageModelIds`（WaLingo 模型配置可勾选保存）；
    额度改读 `/trae/api/v2/pay/web_user_ent_usage` 并映射成 `total/used/left/expiring`。
  - **上下文大小可调**：解析模型 `context_window_tokens.max`，按 DSH trae 规则给出 `contextBudgetOptions`
    （dev / 500K / Max，只有一档时固定）；设置支持 `contextBudgets`，`/v1/models` 输出
    `maxContextWindow`/`contextBudgetOptions`/`contextBudget`。WaLingo 侧模型配置已加 Trae 档位选择器。
- **WorkBuddy 客户端查找修复**：`wbFindExe` 原来只查 `%LOCALAPPDATA%\Programs\WorkBuddy\versions`、
  写死 `WorkBuddy-app.exe`、用字典序取版本（5.10 会排在 5.9 前）。现改为：多查实际安装根目录
  （`LOCALAPPDATA`/`ProgramFiles`/`ProgramFiles(x86)` 下 `WorkBuddy`/`CodeBuddy` 的 `Programs/<名>` 与 `<名>`），
  兼容 `WorkBuddy-app.exe`/`CodeBuddy-app.exe`/`WorkBuddy.exe`/`CodeBuddy.exe`，**按数值比版本**取最新，
  并支持 `HUB_WORKBUDDY_EXE` 环境变量指定自定义 exe 路径。找不到时报错列出已查目录。
  （2026-12-29 起进一步支持自定义安装路径自动发现：进程/快捷方式/卸载注册表/App Paths，见上。）
- **全桥路径可移植性审查**：逐桥核对安装位置/文件名假设，修掉两处硬编码——
  - **Loomy**：原写死 `C:\Users\Public\Loomy`（Windows 在非 C 盘会失效），改用 `%PUBLIC%` 动态解析 + `HUB_LOOMY_DIR` 覆盖。
  - **搭子**：集中为 `dumateAppDir()`（`%APPDATA%\qianfan-desktop-app`）+ `HUB_DUMATE_DIR` 覆盖。
  - **Trae**：storage 候选补 `HUB_TRAE_STORAGE` 覆盖 + `%LOCALAPPDATA%` 兜底（仅桌面 storage.json 源）。
  - 豆包（原生）本就是 `%LOCALAPPDATA%`/`%APPDATA%` 动态多路径 + env 覆盖，无需 exe，已可移植。
  - 各桥路径解析均补单测（模拟非 Administrator 用户 / 非 C 盘 / 自定义目录）。

## 最近更新（2026-12-23）

- **WorkBuddy 就绪判定修复（WaLingo 看不到 WorkBuddy 模型的根因）**：原来只用 `/v2/chat/busy`
  探活，而 busy 走宽松的 chat 网关（只验签名+有效期）——会话被服务端吊销（refresh token revoked）
  时 busy 仍 200、模型目录/计费网关却 401，于是 hub 误报 `loggedIn=true` 但 `/v1/models` 没有
  workbuddy 条目。现在：
  - 探活与目录拉取都在 401/403 时**自动用 refreshToken 刷新一次再重试**（accessToken 分钟级过期可自愈）；
  - 登录探活后再用**目录接口**确认会话真可用，吊销（刷新也 401）则如实报 `loggedIn=false`
    并提示"请在客户端重新登录"，不再误报就绪；
  - 模型目录拉取失败/返回 0 个模型时**写 stderr 日志**（`[hub] 桥 workbuddy ...`），便于排查。
  - 注意：会话被吊销是账号状态，**需在 WorkBuddy 客户端重新登录**才能恢复，hub 代码无法凭空救活。
- **`/v1/models` 统一补 `bridgeLabel`**（豆包 / 百度搭子 / 讯飞 Loomy / WorkBuddy），与 `bridge`/`id`/
  `label`/`raw`/`contextWindow`/`contextBudget`/`inputModalities` 一起供宿主模型卡片直接展示。
- 新增 `adapters/workbuddy_models_test.go`：覆盖 401→刷新→重试解析、直接 200 解析、吊销报错三条路径。

## 最近更新（2026-12-22）

- **搭子签到/抽奖修复**：上游活动接口要求 `dumate-version`；hub 现在读取本机
  `%APPDATA%\qianfan-desktop-app\app.json` 的客户端版本（读不到回退 `1.0.102.652`），
  签到/抽奖发送版本头与桌面客户端头；签到还会校验上游 `code/success`，不再把 `410105` 当成功。
- **2026-12-19 能力字段**：`/v1/models` 新增 `contextWindow`、`contextBudget`、`inputModalities`、
  `reasoning`；`/api/bridges/doubao|dumate|workbuddy/settings` 补齐 `contextBudgets`、
  `enabledModelIds`、`autoLevels`、`imageModelIds`、`offModelIds`、`defaultThinkingEfforts` 等设置；
  同时修复了 `doubao.context` 长期为 0 与模型识图标记缺失的问题。完整同步说明见
  `E:\AI-HUB\交付-hub组件-2026-12-19变更同步说明.md`。

---

## 一、跑起来

```bash
go build -o hub.exe ./cmd/hub
./hub.exe --port 0
```

启动后 stdout 会打两行（**契约的一部分，别改格式**）：

```
HUB_PORT=64089
HUB_URL=http://127.0.0.1:64089
```

宿主读到端口后，`http://127.0.0.1:<port>` 就是全部入口。

| 参数 | 说明 |
|---|---|
| `--port 0`（默认） | 系统自动分配空闲端口，绝不会撞端口 |
| `--port 8787` | 指定端口（调试用），被占则报错退出 |

浏览器打开 `HUB_URL` 能看到自带的最小 UI（样式与 WaLingo 的 AI 面板同一套 token）。

---

## 二、HTTP 契约

### 管理面（宿主 UI 用）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/health` | 组件活着吗 |
| GET | `/api/bridges` | 所有桥：`{id,label,hint,running,loggedIn,port,accounts,quota,message}` |
| POST | `/api/bridges/{id}/start` | 启动（自动找空闲端口） |
| POST | `/api/bridges/{id}/stop` | 停止 |
| POST | `/api/bridges/{id}/login` | 触发登录，返回 `guide`（见下） |

`guide` 三种形态，宿主按它画登录界面：

```json
{"mode":"auto","message":"已自动读取本机登录态"}          // 免交互
{"mode":"qr","image":"data:image/png;base64,..."}        // 扫码
{"mode":"form","fields":["phone","password"]}            // 表单
```

### 扫描窗口（一次识别本机所有 AI 登录态）

用户不用一个个点登录：开一个窗口，挨个打开 AI 客户端，hub 反复尝试**无交互抓取**，
谁先就绪谁先算抓到。

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/api/scan/start` | body `{seconds:180}`，开始窗口（默认 180，上限 900） |
| GET | `/api/scan/status` | `{active,remaining,captured,total,bridges:[{id,state,message}]}` |
| POST | `/api/scan/stop` | 提前结束 |

`state`：`captured`（已抓到）/ `waiting`（等待中）/ `probing`（检测中）/
`failed`（窗口内没抓到）。每 2 秒扫一轮，各桥并发。

### 模型面（任何 OpenAI 客户端都能用）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/v1/models` | 聚合所有已登录桥的模型，`id` 带桥前缀；每模型带 `inputModalities` 与 `media` 能力对象 |
| POST | `/v1/chat/completions` | 按 `model` 前缀路由到对应桥；支持统一媒体输入，响应带 `media` 回执 |

模型 id 形如 `loomy/spark-x`。不带前缀时按上游原始 id 在所有桥里找。
转发时会自动把前缀剥掉，桥收到的是它认识的原始 id。

```bash
curl http://127.0.0.1:64089/v1/chat/completions \
  -H 'Content-Type: application/json' \
  -d '{"model":"loomy/spark-x","messages":[{"role":"user","content":"你好"}]}'
```

### 媒体输入统一接口（宿主接入标准，2026-12-29 起）

任何宿主（WaLingo 或未来其它软件）只按这一套标准接 hub；**不要自己按桥搬图片/抽文件**，
也不要假设某个下游客户端认 OpenAI 多模态数组——那是 hub 适配器的事。

**请求**：继续用 OpenAI `messages`；`content` 可以是字符串，也可以是多模态数组，
图片 `{"type":"image_url","image_url":{"url":"data:image/...;base64,..."}}`（或 http(s) URL）、
文件 `{"type":"file","file":{"filename":"app.log","mime_type":"text/plain","file_data":"data:text/plain;base64,..."}}`，
**可以出现在任意一条消息里**。可选顶层 `"media_policy":"strict"`（默认「尽量发送 + 明确回执」；
strict 时任一媒体未送达即报错）。`detail` 等额外字段忽略、不报错。

**响应**：`x-request-id` 响应头 + 顶层 `media` 回执（非流式；hub 目前对 `stream:true` 也只回非流式 JSON，含同样回执）：

```json
"media": {
  "requestId": "req-...",
  "received":  {"images": 5, "files": 2},
  "delivered": {"images": 5, "files": 0},
  "textFallback": [{"filename": "app.log", "chars": 6000, "truncated": true}],
  "dropped": [{"kind": "file", "filename": "photo.pdf", "reason": "unsupported_file"}],
  "errors": []
}
```

- 媒体没有真正送到模型就一定会在 `dropped` / `textFallback` 里体现，不会静默消失。
- 文本类文件（`text/*` 与 `.log/.txt/.json/.md/.csv/.xml/.yaml/.js/.ts/.py/.html/.css` 等）统一由 hub
  抽出末尾 `maxTextFallbackChars` 字、带文件名注入上下文；二进制文件在当前没有桥支持原生上传 →
  默认进 `dropped`（strict 时返回 `unsupported_media`）。
- 图片超过模型上限：按消息顺序保留**最新 N 张**，更早的进 `dropped`（strict 时 `media_count_exceeded`）；
  单张 data URI 超过 `maxImageBytes` 进 `dropped`（strict 时 `media_too_large`）。
- 模型不支持该模态（如纯文本模型收到图片）：直接 `400 unsupported_media`，不会转给上游。

**能力发现**：`GET /v1/models` 每个模型带：

```json
{
  "id": "doubao/auto",
  "inputModalities": ["text", "image", "file"],
  "media": {
    "maxImages": 6, "maxImageBytes": 25165824,
    "maxFiles": 3, "maxFileBytes": 8388608, "maxTextFallbackChars": 6000,
    "supportsHistoryImages": true, "supportsNativeFiles": false, "fileTextFallback": true
  }
}
```

宿主请**只按这里声明的能力送媒体**（引擎/前端据此控制识图开关、张数上限与文件入口）；
hub 的声明以「经这条桥能真正送到模型」为准，不拿上游模型 metadata 虚报：

| 桥 | 图片 | 文件 |
|---|---|---|
| 豆包 | 识图模型支持（6 张 / 单张 24MB；历史消息的图由 hub 聚合上传） | 不原生；文本类 hub 抽文本（末尾 6000 字），二进制 `dropped` |
| 百度搭子 | 目录标 `image` 的模型支持（保守声明 1 张 / 8MB） | 同上（文本兜底） |
| WorkBuddy | 目录/`imageModelIds` 判定的识图模型支持（保守声明 1 张 / 8MB） | 同上 |
| 讯飞 Loomy | 上游 `capabilities.vision && input_modalities` 含 `image` 的 chat 模型（50 张 / 单张 10MB；http 图由 hub 转 data URL） | 文本兜底 |
| Trae | agent-v3 资源上传；`multimodal` 或 `imageModelIds` 勾选的模型（50 张 / 单张 8MB / 单次总 20MB） | 文本兜底 |
| OpenAI 协议 API 源（`openai-*`） | 按源配置声明（默认文本；设 `supportsImages`/`imageModels` 后支持图片，20 张 / 单张 8MB） | 文本兜底 |

**错误响应**（媒体相关，错误对象在 `error` 下）：

```json
{"error": {
  "code": "unsupported_media", "message": "当前模型不支持 image 输入",
  "type": "invalid_request_error", "adapter": "trae", "stage": "parse",
  "media": {"requestId": "req-...", "received": {...}, "delivered": {...},
             "textFallback": [], "dropped": [{"kind": "image", "reason": "unsupported_image"}], "errors": []}
}}
```

稳定 code：`unsupported_media`、`media_count_exceeded`、`media_too_large`、`media_upload_failed`、
`adapter_media_error`、`invalid_media_part`。上传/适配器失败时附 `adapter`、`filename`（失败的媒体名）、
`stage`（parse / upload / commit / provider）与 `media.requestId`。

**日志**：每次 `/v1/chat/completions` 向 stderr 写一行 JSON：
`requestId, bridge, model, stream, received, delivered, textFallback, dropped, stage, errorCode, errorMessage, latencyMs`
（文件名最多 80 字符，不含 base64/文件正文/密钥）。设 `HUB_MEDIA_DEBUG=1` 会额外输出逐条媒体处理阶段日志。

---

## 三、宿主怎么接

**Electron（WaLingo）**

```js
const cp = spawn(path.join(resourcesPath, "walingo-ai-hub.exe"), ["--port", "0"]);
let buf = "";
cp.stdout.on("data", d => {
  buf += d;
  const m = buf.match(/HUB_PORT=(\d+)/);
  if (m) aiHubPort = Number(m[1]);   // 之后 fetch(`http://127.0.0.1:${aiHubPort}/api/bridges`)
});
```

**Go + WebView2**

```go
cmd := exec.Command(hubPath, "--port", "0")
out, _ := cmd.StdoutPipe()
cmd.Start()
sc := bufio.NewScanner(out)
if sc.Scan() { /* 解析 HUB_PORT=xxxxx */ }
// WebView2 里前端直接 fetch http://127.0.0.1:<port>/api/bridges
```

两边用**同一套契约**，UI 各写各的。

### 宿主接入原则（所有宿主通用，不针对某一个软件）

hub 是组件：它能做什么、提供什么接口，一律由 HTTP 契约告诉宿主；宿主不按桥写分支。

- **能力发现**：`GET /v1/models`（模型、`contextWindow`/`contextBudget`、`inputModalities`、`media` 媒体能力、
  `reasoning` 等）、`GET /health`、`GET /api/bridges`、`GET /api/order`、`GET /api/bridges/{id}/settings`。
  宿主 UI 的识图开关、图片张数、文件入口、上下文档位等一律按这些字段渲染，不要自己猜桥能力。
- **对话**：`POST /v1/chat/completions`（OpenAI 兼容 + `media` 回执 + `x-request-id` + 稳定错误 `code`）。
  请求失败请按 `error.code` 分支（不要解析 `message` 文案）。
- **账号/额度/签到/设置**：`GET /api/bridges/{id}/accounts`、`GET /api/bridges/{id}/quota`、
  `POST /api/checkin/...`、`GET/POST /api/bridges/{id}/settings` 等（见上面接口表）。
  签到/抽奖、号池切号等能力由 hub 实现，宿主只负责展示与调用。
- **媒体输入**：统一按上面「媒体输入统一接口」送 `messages` 并读取回执；不要按桥搬图、抽文件、
  也不要假设下游客户端接受 OpenAI 多模态数组——那是适配器的事。
- 新增一个宿主/新增一个桥都只面向这套契约；桥的差异只存在于 `adapters/`。

---

## 四、加一个桥

实现 `adapters.Adapter` 接口（见 `adapters/adapter.go`），然后在 `cmd/hub/main.go` 注册：

```go
reg.Register(adapters.NewLoomy("loomy", "讯飞 Loomy"))
```

接口方法：`Info / Start / Stop / State / Models / Chat / MediaCapabilities / Login / AutoCapture`。
其中 `MediaCapabilities(model)` 声明经本桥这个模型能真正送达的图片/文件能力（`/v1/models` 的 `media` 来源），
拿不准就返回不支持——不要为了好看虚报。
适配器内部通常就是「spawn 桥进程 + 走它自己的 HTTP」，桥用什么语言写都无所谓。

端口由 `core.Registry` 统一分配后传给 `Start(ctx, port)`，适配器**不要自己写死端口**。

---

## 五、目录

```
cmd/hub/        入口（端口协商、看门狗、优雅退出）
core/           注册表（注册/启停/端口分配/模型聚合/路由）+ 扫描窗口（scan.go）
adapters/       桥适配器
  adapter.go      接口（Info/Start/Stop/State/Models/Chat/Login/AutoCapture）
  doubao.go       豆包：spawn doubao2api.exe，读本机客户端 Cookie，**真能对话**
  probe.go        探测型：只看本机 Cookie 在不在，转发待接入（不装能用）
  mock.go         骨架自检假桥
api/            HTTP 服务（server.go）+ 自带 UI（web/）
bridges/doubao/ 桥运行时（doubao2api.exe + LICENSE）
```

### 当前四个桥的状态

| 桥 | 登录态来源 | 对话 | 额度 | 签到 |
|---|---|---|---|---|
| 豆包 | `%LOCALAPPDATA%\Doubao\User Data` | ✅ | ✅ | ✅ |
| 讯飞 Loomy | `C://Users//Public//Loomy//<hash>//userData//auth-session.json` | ✅ | ✅ | ✗（自动发放） |
| 百度搭子 | `%APPDATA%\qianfan-desktop-app\auth.json`（AES-GCM） | ✅ | ✅ | ✅（另有抽奖） |
| WorkBuddy | 明文 `Tencent-Cloud.genie-ide-cn@codebuddycn.info`，回退加密 `workbuddy-desktop.info` | ✅ | ✅ | ✅ |

### 按账号的积分 / 签到 / 抽奖（2026-12-16 升级，对齐 DSH 插件）

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/bridges/{id}/accounts` | 号池明细（账号 id 形如 `名字#序号`，豆包为账号 id） |
| GET | `/api/bridges/{id}/accounts/quotas` | 每个账号的积分（并发；失败行带 `error`） |
| GET | `/api/bridges/{id}/accounts/{accountId}/quota` | 单账号积分 |
| POST | `/api/bridges/{id}/accounts/{accountId}/checkin` | 单账号签到 |
| POST | `/api/bridges/{id}/accounts/checkin` | 该桥全部账号签到 |
| POST | `/api/checkin/accounts/all` | 所有桥所有账号签到 |
| POST | `/api/bridges/{id}/draw` | 当前活跃账号抽奖（搭子） |
| POST | `/api/bridges/{id}/accounts/{accountId}/draw` | 单账号抽奖（搭子） |
| GET | `/api/bridges/{id}/accounts/{accountId}/points?from=&to=&page=&limit=` | 近 30 天积分流水（搭子；from/to 为 YYYY-MM-DD） |
| POST | `/api/bridges/{id}/accounts/{accountId}/active` | 切换该桥当前活跃账号（搭子 / Loomy / 豆包 / Trae） |
| POST | `/api/bridges/{id}/accounts/export` | 导出账号转移文件（目前 Trae；body `{"ids":["trae-0"]}`，返回 DSH 兼容 JSON 数组） |
| POST | `/api/bridges/{id}/accounts/import` | 导入账号转移文件（目前 Trae；body 为数组 / `{accounts:[...]}` / `{text:"<数组>"}`，1MB 上限） |
| GET | `/api/cooldowns` | 全部桥当前冷却（按桥 id 分组，含账号/模型粒度、错误码、来源、恢复时间；不含凭据） |
| GET | `/api/bridges/{id}/cooldowns` | 单个桥当前冷却（`{key: {active, code, source, remainingMs, retryAtMs}}`） |
| GET / POST | `/api/automation` | 自动签到/自动抽奖配置（默认关闭，北京时间每天一次，配置存 `data/hub-automation.json`） |
| POST | `/api/automation/run` | 立即执行 `{"task":"checkin"|"draw"}` |

`GET /api/bridges` 增加能力标志：`supportsAccountQuota`、`supportsAccountCheckin`、`supportsDraw`、
`supportsPoints`、`supportsAccountSwitch`。
`GET /api/bridges/{id}/accounts` 每行在冷却时附 `cooldownRemainingMs`/`retryAtMs`/`cooldownCode`/`cooldownSource`，
响应顶层另带 `cooldowns`。`POST /v1/chat/completions` 若命中的桥处于冷却，错误响应会带
`Retry-After`（秒）、`X-Hub-Retry-After-Ms`、`X-Hub-Retry-At-Ms`、`X-Hub-Cooldown-Code`、
`X-Hub-Cooldown-Key` 响应头，以及 `error` 内的 `retry_after_ms`/`retry_after_seconds`/
`retry_at_ms`/`cooldown_code`/`cooldown_source`/`cooldown_key` 字段，调用方可据此主动退避。
冷却来源：`upstream-message`（上游明确给出重置时间）、`retry-after-or-local`（搭子/Loomy 从
`Retry-After` 解析或本地 60s 兜底）、`local-exponential-backoff`（Trae/豆包本地退避，上游未给恢复时间）。

### 宿主可编排的路由/闸门契约（v1，面向未来新桥）

**hub 不写死任何并发阈值或桥列表**：闸门默认 0（不限），策略落 `<dataDir>/routing-policy.json`，
未设置时与旧行为完全一致。宿主通过 `GET /api/routing` 一次拿到能力声明、当前策略、桥顺序、
闸门占用与冷却；`capabilities.bridges` 是运行时发现的开放集合（新增桥自动出现）。

| 能力 | 接口 | 语义 |
|---|---|---|
| 能力发现 | `GET /api/routing`、`GET /api/routing/capabilities` | `schemaVersion=1`、`bridges[]`（含 `enabled`/能力标志）、`enforcedGates`/`delegatedGates`、`rotationModes`、`onSaturated`、`endpoints`、`semantics` |
| 选用哪几个桥 | `GET / PUT /api/routing/enabled` | body `{"enabledBridges":["trae"]}` 或 `{"bridges":[...]}`；`null`/`[]` = 全部。未列出的桥不出现在 `/v1/models`、不参与 auto 路由；显式指定未启用桥报错 |
| 桥优先级 | `GET / POST /api/order` | 决定尝试顺序，不是排除 |
| 桥内账号顺序 / 固定号 | `POST /api/bridges/{id}/order`、`POST /api/bridges/{id}/accounts/{aid}/active` | 账号级轮号与冷却由各桥自管 |
| 轮换 | `GET / PUT /api/routing/rotation` | `mode`: `ordered`（默认）/ `sticky`（不换桥）/ `round_robin`；`maxBridgeFallback`: 最多尝试几个桥（0=不限） |
| 总闸门 / 单桥闸门 | `GET / PUT /api/routing/gates` | `maxConcurrentGlobal`、`maxConcurrentPerBridge`（`{桥id: N}`）、`onSaturated`: `wait`（最多 `queueTimeoutMs`）/ `fail`（立即 429 + `Retry-After`）；0=不限 |
| 冷却透出 | `GET /api/cooldowns`、`GET /api/bridges/{id}/cooldowns`、`/v1/chat/completions` 错误头/字段 | 见上一节 |
| 统一 source 视图与管理 | `GET /api/sources`、`POST /api/sources`、`PATCH/DELETE /api/sources/{id}`、`POST /api/sources/{id}/test` | 本机桥与 OpenAI 协议 API 源放在同一列表，`apiKey` 只写不读（只回 `hasKey`/`keyMask`/`baseurlHost`）；旧 `/api/openai-sources` 保留 |
| 账号级模型/识图模型设置 | `GET/POST /api/bridges/{id}/accounts/{aid}/settings` | `enabledModelIds`/`imageModelIds`，空=继承桥级/全部；路由按账号级设置挑选账号（activeAccount 优先，不允许则按池内顺序换账号并在本次调用后恢复），无账号允许时跳过该桥 |
| 单桥生命周期 | `POST /api/bridges/{id}/start \| stop \| login` | 宿主按需启用/重新读取登录态 |

策略支持整体 `PUT / PATCH /api/routing` 部分字段更新，也支持 `PUT /api/routing/{enabled,rotation,gates}` 分段更新；
未知的桥 id 或不认识的字段一律 400，不静默忽略。闸门满时返回 `429` + `code: "hub_gate_saturated"` +
`Retry-After`，并带 `X-Hub-Gate-Scope`/`X-Hub-Gate-Bridge` 头。
`rotation.mode=random` 仅对 auto 路由生效：每次随机打乱候选 source 顺序（允许连续选中同一个），
`enabledSources` 与 `enabledBridges` 同义；`/v1/models` 保留 `bridge` 并附 `sourceId`/`sourceKind`/
`sourceLabel`/`vendor`/`raw`，同 raw 模型在多个 source 中不合并，裸模型名歧义时返回 `ambiguous_model` 与候选列表。
**账号级并发不在 hub 层强制**（`delegatedGates` 如实声明由各桥号池自管），避免给宿主虚假承诺。
账号 id 可能含 `#`（如 `刑刑星#0`），放进 URL 时请 **encodeURIComponent**（`%23`）。
`GET /v1/models` 的模型对象里新增 `creditMultiplier`（上游有就带，没有就不出现；0 表示免费）。
> 账号导出接口会返回 access/refresh token（与 DSH 插件账号转移文件同格式），属于敏感数据：
> 只在本机受信任的宿主里调用并妥善保管导出文件；建议设置 `HUB_API_TOKEN` 保护 `/api/*`。

### 层级关系：桥 = 厂商，厂商下面是号池，模型目录是厂商级的

- **桥（adapter）= 厂商**（豆包 / Loomy / 搭子 / WorkBuddy）。同一个桥可以有多份账号登录态（号池）。
- **模型目录属于厂商级，不按账号拆分**：`/v1/models` 的 id 形如 `厂商/模型`（如 `dumate/qwen4-max`、
  `loomy/spark-x2.6`）；同一厂商下切账号**不会改变模型列表**。
- 账号维度只影响四件事：用哪份凭据发对话、按账号查额度、按账号签到/抽奖/查流水、以及谁是当前 active。
- 如果上游存在"目录里有、但这个账号没有权限"的情况（例如某些模型的账号级 403），hub 不会按账号裁剪
  目录，而是如实返回那次请求的上游错误。

各桥当前能力：

| 能力 | 豆包 | Loomy | 搭子 | WorkBuddy |
|---|---|---|---|---|
| 查额度（活跃账号） | ✅ | ✅ | ✅ | ✅ |
| 按账号查额度 | ✅ | ✅ | ✅ | ✅（单账号） |
| 每日签到 | ✅ | ✗（每日自动发放） | ✅ | ✅ |
| 按账号签到 | ✅ | ✗ | ✅ | ✅（单账号） |
| 每日抽奖 | ✗ | ✗ | ✅ | ✗ |
| 自动签到/自动抽奖 | ✅（开关在 `/api/automation`） | — | ✅（签到+抽奖） | ✅（签到） |
| 积分流水 | ✗ | ✗ | ✅ 近 30 天 charge+usage | ✗ |
| 积分到期提醒 | ✗ | ✗ | ✅ `quota.expiring`（最近到期日合计） | ✗ |
| 切号（活跃账号） | ✅ | ✅ | ✅ | ✗（单账号） |
| 模型积分倍率 | ✗ | 部分（名称含 `（x0.8）` 时） | ✗ | ✅（`credits: "x0.29 credits"` 等） |

### 与原版 DSH 插件功能的对照

已对齐：**多账号池 + 按账号额度/签到、每日签到批量签、搭子每日抽奖、自动签到/抽奖（默认关）、
豆包真实额度看板数据 + 天天领额度签到、Loomy 积分、WorkBuddy 签到、搭子近 30 天积分流水与到期、
手动切号、模型积分倍率（WorkBuddy，Loomy 名称里带倍率时）**。

暂未搬进 hub 的（原版插件有、hub 仍是宿主自画）：
模型活动徽标（WorkBuddy/Trae 的促销 5 折等）、号池自动换号策略面板、
用量统计（tps/usage）、账号导出/导入、诊断面板、WorkBuddy benefit 领取、豆包活动记录。
这些不影响现有 `/v1/chat/completions` 与上面的积分/签到接口。

合计 **109 个模型**：豆包 25 + Loomy 12 + 搭子 33 + WorkBuddy 39。

### WorkBuddy 的两份登录态（踩过的坑）

同账号有两份文件，**必须优先读明文那份**：

1. `Tencent-Cloud.genie-ide-cn@codebuddycn.info` —— 明文 token，CodeBuddy IDE 侧写入，实测最新且全 200
2. `workbuddy-desktop.info` —— WorkBuddy 桌面端的**加密信封**（`$wbEncrypted`）；
   客户端久未刷新时里面的 refreshToken 可能已被服务端撤销，此时 chat 网关能过、billing 网关 401

加密信封的解密（保留作回退，社区方案）：向客户端自己的 Electron 绑定索取密钥 ——
`ELECTRON_RUN_AS_NODE=1 <versions/最新/WorkBuddy-app.exe> -e "…_linkedBinding('electron_browser_workbuddy_storage').loggerGet()"`
→ `atRestSecretKey`；`key=SHA256(atRestSecretKey 字符串)`、`keyId=SHA256(key).hex()[:16]`，
`AES-256-GCM` 解密，AAD 按 `WB-AAD\0 + 01 + lp(WBEV1) + lp(sym-v1) + uint32BE(suite) + lp(keyId) + 02 00 00`。

### WorkBuddy 的请求约定（照抄 chat.js / signin.py）

- chat 上游**只吃 `stream:true`** ⇒ Go 侧发 SSE、自己聚合成非流式返回
- 头是官方客户端一整套：`X-Stainless-*`(8) + `X-Agent-*`(4) + `X-Client-Version/Platform/Product` +
  `X-IDE-*` + `X-Conversation-*` + `X-CodeBuddy-Request:1` + `traceparent`；billing 只要精简套 + `UA: WorkBuddy`
- 额度路径 **不带 `/v2`**（`/billing/meter/get-user-resource-summary`），带 `/v2` 是 404
- body 首条必须 `system`，`developer` 要归一成 `system`

合计 **70 个模型**：豆包 25 + Loomy 12 + 搭子 33。

### 搭子为什么也能纯 Go（照抄 dumate2api）

| dumate2api | Go 对应 | 作用 |
|---|---|---|
| `src/auth-import.js` | `dumate.go` | 读 `auth.json` 的 cookies（`[12B iv][16B tag][ciphertext]`）+ `.cookie-key`，AES-256-GCM 解密 |
| `src/web-pool.js` | `dumate.go` | Cookie → `token/get` 换 36 字符 token，提前 5 分钟刷新 |
| `src/dumate-web-api.js` | `dumate.go` | 网关 `dumate-svc.baidu.com/gateway/apis/v1` 转发 |
| `src/dumate-catalog.default.json` | `dumate-catalog.go` | 33 个模型清单（embed 进二进制） |

三个关键细节都是从它的注释里抄的，不是猜的：**tag 前置的排布**、**统计域过滤清单**、
**token 提前 5 分钟刷新**。

### 额度与签到（有就抄，没有就明确说不支持）

| 能力 | 豆包 | 讯飞 Loomy | 百度搭子 | 接口 |
|---|---|---|---|---|
| 查额度 | ✅ `credit/get_credit_num_optional_tasks` | ✅ `/points/records` | ✅ `quota_overview` | `GET /api/bridges/{id}/quota` |
| 每日签到 | ✅ doubaolib `DailyCheckIn` | ✗（每日额度自动发放，无需签） | ✅ `loginBonusInfo` + `loginBonus` | `POST /api/bridges/{id}/checkin` |
| 抽奖 | ✗ | ✗ | ✅ growth-plan/draw | `POST /api/bridges/{id}/draw` |
| 一键全签 | — | — | — | `POST /api/checkin/all`、`POST /api/checkin/accounts/all` |

`/api/bridges` 会返回 `supportsQuota` / `supportsCheckin`，宿主据此决定显示什么按钮；
不支持的桥调用会明确报"XX 不支持查额度/签到"，不做假界面。

**搭子签到的一个坑（照抄 dumate2api issue #19/#26）**：`www.dumate.cn` 对签到等动作
固定返回裸 403 `{"error":"forbidden"}`、对 `quota_overview` 返回空 200；同一个 Cookie
换 `dumate.baidu.com` 全部正常。所以请求要先试 `www.dumate.cn`，遇「裸 403 / GET 空 200」
自动换域重试一次。

### 密码表单（可选，session 过期自动续期）

点「登录」时若本机读不到登录态，会返回 `mode=form`，UI 弹手机号+密码表单，
提交到 `POST /api/bridges/{id}/credentials`。密码只存本机（`data/<桥>/account.json`，0600）。
不填也能用，只是过期后要回客户端重新登录。

### Loomy 为什么能纯 Go（照抄 loomy2api 的实现）

组件把 loomy2api 的**四个核心文件全部翻成 Go**，不是只做最小转发：

| loomy2api | Go 对应 | 作用 |
|---|---|---|
| `constants.py` | `loomy_constants.go` | 端点、客户端签名常量、设备身份默认值、兜底模型表 |
| `signer.py` | `loomy_crypto_signer.go` | 账号服务的 9 行 stringToSign + HMAC-SHA1 签名 |
| `crypto.py` | `loomy_crypto_signer.go` | RSA/PKCS#1 v1.5 加密密码 |
| `account.py` | `loomy_account.go` | getPuKey / 密码登录 / 短信登录 / userinfo / logout |
| `upstream.py` | `loomy.go` | 模型网关转发（4 个 header + traceparent） |
| `server.py` | — | 不用抄：hub 自己就是对外服务 |

**登录态三级获取**，每级都真实打一次 `/models` 验活，不靠"文件存在"或"日期没过期"猜：

1. 组件自己上次存下的 session
2. 官方客户端的 `auth-session.json`
3. 存好的手机号+密码 → 走 `account.py` 那套自动登录

**自动续期**：请求遇到 401/403 时，若存了密码会自动重登一次再重试。
密码是可选的——不填就只在客户端登录（组件不碰你的密码）。

验证过的：`getPuKey` 返回 216 字符公钥（说明签名被账号服务接受）、RSA 加密成功、
`loomy/spark-x2.6` 真实对话。

### 当前四个桥的状态

`adapters/mock.go` 是骨架自检用的假桥：验证「端口分配 → 启动 → 登录 → 列模型 → 转发」整条链路。

---

## 集成到 WaLingo（替换现有豆包桥）

WaLingo 侧原有的 `watl-crm/bridge-manager.js` 是**单桥**（spawn `bridge/doubao2api.exe`，固定 127.0.0.1:10086）。
现在改成**优先 spawn `bridge/hub.exe`**，对外仍是 10086，宿主 `server.js` 一行都不用改。

### 为兼容而加的端点/字段（hub 侧）

| 宿主依赖 | hub 兼容做法 |
|---|---|
| `GET /health` 读 `ready/accounts/warnings` | 返回 `{ready:<已登录桥数>, accounts:<账号合计>, warnings:[]}` |
| `GET /v1/models` 读 `m.doubao.name/context` | 每个模型补 `doubao:{name,context}` |
| `GET /v1/credits`（判登录态） | 新增：聚合各桥额度，返回 `{ok,credits:{<桥>:…}}` |
| `POST /v1/chat/completions` 传裸模型名 `auto` | 无前缀时默认路由（实测 `auto` 回“收到”） |
| `bridge-state.json` 的 `accounts[]` | 豆包桥状态文件对齐 `<data>/bridge-state.json`（`--data <userData>`） |

### WaLingo 侧改动（已备份到 `watl-crm/_backup_bridge_<时间戳>/`）

- `bridge-manager.js`：`exePath()` 优先 `hub.exe`、`start()` 给 hub 传 `--port 10086 --data <userData>`、
  `reimport()` 在 hub 模式下调 `POST /api/bridges/doubao/login`（hub 没有 `-import` 参数）
- `package.json` 不用改 —— `extraResources` 已把整个 `bridge/` 目录打包进去

---

## 2026-12-17 独立组件健壮性增强（面向多宿主复用）

- **搭子模型目录实时化**：从网关 `/gateway/apis/v1/models` 拉取并过滤非对话条目；缓存 10 分钟，
  失败回退旧缓存/静态目录。实测网关 46 个 → hub 对话模型 22 个：`glm-5` 等新模型可见，
  `glm-54` 等已下架模型不再暴露。
- **豆包模型目录/倍率/推理档位实时化（对齐 DSH doubao-plus）**：
  - 客户端 `Preferences` 菜单优先；读不到时请求 HTTP `POST /alice/slot/action_bar_v3/brief_list`
    （实测 20 个）并落盘 `doubao-models-http.json`（10 分钟）；再失败才回退静态 `registry.Builtin`。
  实测客户端缓存 22 个 + 固定开放 `image-gen` = **23 个**，与 DSH `doctor` 的“开放 23 个（含第三方 17 个）”一致。
  - 照 DSH `rateOf(tag_list)` 解析计费/活动文案（"限时优惠 0.05x"），`/v1/models` 增加
    `creditRateText`、可解析时的 `creditMultiplier`；每个模型还输出 `reasoningLevels`
    （如种子模型的 低/中/高、DeepSeek 的 低/中/高/极高/最高）。
  - 动态菜单里未在内置表的模型（`seed-2-2-preview`、`person-qwen4-max` 等）映射到
    `model_item_key` / `agent_mode` 后可直接对话；工作任务型模型（DSH 也标 `task_mode:true`
    的 `seed-2-2-preview`）实测走工作模式成功。
- **豆包额度改为 DSH 同款订阅摘要接口**：`POST /alice/commerce/sale/subscription/quota/summary/`
  （`product_line=membership`），解析月度/活动赠送窗口（`window_limit_section`、`incentive_quota_section`），
  返回 `plan`、`planActive`、`exhausted`、`windows`（used/total/百分比/到期时间）、`available/total/used`。
  原 `CreditSummary` 在部分账号恒为 0，已替换。实测与 DSH `doctor`/`probe` 对比：
  `免费体验；monthly=0% used；bonus=7/2400；可用 4535`，hub 数值完全一致。
- **豆包 reasoning_effort 对齐**：接受 `reasoning_effort`（OpenAI 拼写）并按 DSH 映射成豆包档位序号
  low→3 / medium→4 / high→5 / xhigh→6 / max→7；默认 high（DSH `buildChatBody` 的默认档），
  off/none 关闭深度思考。实测 `seed-2-2-preview` + `reasoning_effort=low` 与默认档均正常对话。
- **豆包生图（Seedream）**：照 DSH 把生图接到 `POST /v1/images/generations`（OpenAI Images 形状），
  走「图像生成」技能；`/v1/models` 固定开放 `doubao/image-gen`（豆包 生图 Seedream 5.5），
  `doubao/image-gen` 走 `/v1/chat/completions` 时返回图片 URL。实测真实生成 1 张成功
  （约 13 秒，返回图片 URL）；空 prompt 返回 400。
- **豆包读图（多模态图片输入）**：`messages[].content` 里的 `image_url`（data:image base64 或
  http/https）支持；只取最后一条 user 消息（DSH 同规则），用 doubaolib `UploadImage` 上传成资源
  URI 后塞进 attachment block。实测 1x1 红 PNG → 回答 "Coral"；任务模式图片也走同一上传链。
- **豆包工具调用（提示词模拟，DSH 实验性功能）**：调用方带 `tools` 时把工具契约写进 prompt，
  解析模型输出的 ```doubao-tool fenced JSON，做工具白名单 + 参数 JSON-Schema 校验，还原成
  OpenAI `tool_calls`（`finish_reason=tool_calls`），`role:"tool"` 折叠成 `[tool result] ...`。
  实测 `local_echo` 请求正确返回 `tool_calls`；不做原生 tools 透传（豆包服务端会忽略）。
- **豆包工作任务 tool_local**：按 DSH 当前协议实现——请求带 `general_task_param`（workspace、
  runtime_type=2、local device_id/aid、task_input_json），并发跑 `msg/ack` 确定性 msg_id
  应答器（`${uniqueKey}:${deviceId}:${aid}:message:${seq}`），处理 `.sessions/` 内的 workspace
  bookkeeping 并回 `upload_command_result` + `msg/complete`；遇到 `agent_finished` 收尾。
  旧 `workturn` 的 `fetch_agent_miss` 协议与 `agent` 沙箱代码已删除（旧协议会导致卡死）。**没有声明工具的调用方默认走普通
  对话模式**（hub 没有 DSH 宿主的工具层，强行 Agent-GeneralTask 会在需要本地工具时无限等待）；
  带 `tools`（或 `HUB_DOUBAO_TASK_TOOLS=1` 强制）时才走任务模式。实测：普通对话 4.8s、读图 4.8s、
  无工具本地文件请求 4.8s 明确拒绝、带 tools 的任务模式+工具模拟 5.5s 返回 tool_calls。
  `HUB_DOUBAO_TASK_DEBUG=1` 可开应答器日志。
- **豆包项目模式**：照 DSH 补齐 `/im/project/list`（cmd 4605）、`/im/project/create`（cmd 4600）、
  `/im/project/delete`（cmd 4602）；`conversation_init_option.project_id` 与
  `general_task_param.task_input_json.project_context` 同时下发（project 会话按工作任务形态：
  agent_mode=1 / mode_id=3）。配置方式：请求里的 `project_id` / `project_name`，或环境变量
  `HUB_DOUBAO_PROJECT_ID` / `HUB_DOUBAO_PROJECT_NAME`（id 优先；只给名字时按账号查/建）。
  实测：创建测试项目 `hub-parity-…` → 带项目 ID 经 hub 对话成功（3.4s）→ 删除项目，未留脏数据。
- **豆包 token 用量/TPS（估算值）**：照 DSH tokens.ts 的字符权重估算消息/工具/回复 token，豆包
  chat 响应带 `usage{prompt_tokens,completion_tokens,total_tokens,estimated:true}`；
  hub 的 `/v1/chat/completions` 响应头带 `X-Hub-Duration-Ms` 与（有 completion_tokens 时）
  `X-Hub-Tokens-Per-Second`，并通过 CORS expose。豆包上游本身不返回原生 token 数，这是估算。
- **豆包 429/风控冷却**：同一账号收到 HTTP 429 冷却 5 分钟、`710022004` 风控冷却 1 小时；
  冷却期内该账号被跳过、不再重复打上游，其它账号可继续；成功后清除。实测账号隔离与清除的单元测试；
  真实 429/风控未人为触发。
- **豆包设置卡（Web UI + API）**：`GET/POST /api/bridges/{id}/settings` 与 Web UI「豆包设置」卡片，
  可编辑 `toolEmulation`、`enabledModelIds`（逗号分隔；保存后清模型缓存立即生效）、`projectId`、
  `projectName`；存 `<data>/doubao-settings.json`（0600）。关闭工具模拟后带 tools 的请求按普通对话
  处理；项目设置为 请求 > 设置 > 环境变量。实测设置读写、模型过滤（23 个 → 1 个）和关闭工具模拟
  后同一 tools 请求不再返回 `tool_calls`。
- **豆包会话统计**：`GET /api/bridges/{id}/stats` + Web UI 设置卡底部显示本进程请求数/错误数/
  token 累计/最近耗时/平均 TPS；仅内存、不存内容或凭据。实测 chat 后 requests=1、token 11、
  平均 TPS 随耗时计算正确。
- **生图落盘**：`/v1/images/generations` 生成的图片会保存到 `<data>/doubao-images/`
  （`HUB_DOUBAO_IMAGES_DIR` 可覆盖），响应 data 项同时带 `url` 与本地 `path`。实测生成 1 张
  1,044,721 字节图片并成功落盘；走 `/v1/chat/completions` 的 `image-gen` 生成图也会落盘（响应仍只带 URL）。
- **单实例锁**：同一个 `--data` 目录只允许一个 hub 进程（Windows 用 `Local\WalingoAIHub-<hash>`
  命名互斥量；其它平台用独占锁文件）。第二个实例退出码 1 并提示已有实例。实测同一 data 目录
  第二次启动被拒。
- **可选 API token**：`--api-token` 或 `HUB_API_TOKEN`；设置后 `/api/*` 与 `/v1/*` 需要
  `Authorization: Bearer <token>` 或 `X-Hub-Token`，`/health` 与静态 UI 保持开放。Web UI 可用
  `http://127.0.0.1:<port>/?token=<token>` 打开一次，前端会记进 localStorage 并清掉 URL。
  默认关闭，不影响现有宿主。实测无 token 返回 401、带 token 返回 200。
- **模型上下文窗口（不再是写死的 0）**：`/v1/models` 每个模型带 `contextWindow`，WaLingo 兼容字段
  `doubao.context` 也是真实值。来源：豆包菜单 `total_window_size`（或内置表 `Context`）、搭子网关
  `/models` 的 `limit.input`、WorkBuddy 上游 `maxInputTokens`（照 DSH workbuddy 插件的
  `parseUpstreamModel`；同一接口 `/v2/enterprises/personal/models` 与 `/v3/config`）、
  Loomy 上游若带则自动识别。WorkBuddy 的 `auto`/`default-model` 是路由决策不是真模型，已过滤
  （40→39）。上游没给的（当前 Loomy 实测没给）保持 0，不编造。实测：豆包 256000/300000、
  搭子 1000000、WorkBuddy 300000/96000/1000000、Loomy 0。ISWFA 侧可按 `contextWindow` 做上下文预算。
- **用户自选上下文预算（WorkBuddy，照 DSH `contextBudgets`）**：`GET/POST /api/bridges/workbuddy/settings`
  的 `contextBudgets`（`modelId → tokens` map）可读写；语义与 DSH 一致——用户预算只缩不放
  （`effectiveContextBudget`：超过原生按原生），删掉 key = 跟随原生。设置后 `/v1/models` 的
  `contextBudget` 与 `doubao.context` 都显示生效预算，`contextWindow` 保留原生值。存
  `<data>/workbuddy-settings.json`（0600）。实测设 `hy4flash=200000` / `deepseek-v4.1-flash=500000`
  后两字段正确生效。这是设置接口，UI 由接入方自行决定。
- **用户自选上下文预算（搭子，照 DSH dumate-pro `contextBudgets`）**：`GET/POST /api/bridges/dumate/settings`
  的 `contextBudgets` 可读写。**语义与 WorkBuddy 不同**（照 dumate-pro 两档）：原生 ≤200K 用原生；
  >200K 时 `saved == native` 表示选原生，其它值（含缺省）按 200K 预算。严格校验（非空 id + 正整数，
  否则整批 400）。存 `<data>/dumate-settings.json`（0600）。实测 `glm-5=1000000`（选原生）、
  `qwen4-max=200000`（200K 档）后 `contextBudget`/`doubao.context` 正确生效。
- **各桥 settings 接口对齐 DSH 插件的真实能力**（宿主有选择权）：
  - 豆包：`toolEmulation` / `enabledModelIds` / `projectId` / `projectName` / `autoCheckin`
    （照 doubao-plus；豆包插件本身没有上下文预算能力）。
  - 搭子：`contextBudgets` / `enabledModelIds` / `autoLevels`
    （照 dumate-pro；`autoLevels={text,mm}→L0/L1/L2` 决定合成模型 `dm-auto-model/text|mm`
    实际打到哪个档位，实测 text=L1 → 请求 `dm-auto-model/text.L1`）。
  - WorkBuddy：`contextBudgets` / `enabledModelIds` / `imageModelIds` / `offModelIds` /
    `defaultThinkingEfforts`（照 workbuddy 插件；**思考强度现在可用**：模型输出
    `reasoning{supportedEfforts,defaultEffort,canDisableThinking}`，Chat 透传 `reasoning_effort`
    并在调用方未传时用 `defaultThinkingEfforts` 的默认值，`offModelIds` 受 DSH 拒绝名单硬拦）。
    实测设 `hy4flash=high` 后模型 `defaultEffort` 变 high；29 个模型带 reasoning 字段。
  - WorkBuddy 模型目录路径改为 `/v2/enterprises/personal/models`（国际版只答 /v2）。
  - 跳过的是插件内部状态（搭子的 `activeAccountId`/`scheduleMode`/`accountRefreshSeconds`），
    hub 有自己的 `/api/automation` 与账号切换接口，不重复照搬。
- **模型识图能力 `inputModalities`**（照 DSH 插件)：`/v1/models` 每个模型带
  `inputModalities`（`["text"]` 或 `["text","image"]`），让宿主知道哪些模型能读图：
  - 搭子：网关 `/models` 的 `modalities.input` 含 `image` → 识图；合成自动模型按 DSH 口径只有
    `dm-auto-model/mm.*` 识图、`text.*` 纯文本（实测 8 个识图模型）。
  - WorkBuddy：`imageModelIds` 用户开关 + DSH 的 `NATIVE_MODALITY_BY_MODEL_ID` 精确表 +
    `supportsImages:false` 一票否决，默认只是预勾选，最终开关是用户保存的 imageModelIds
    （实测 10 个识图模型：hy4flash/hy4std/deepseek-v4.1-flash 等）。
  - 豆包：照 DSH doubao-plus 的 `VISION_MODEL_IDS`（0/3/9，`auto`=9）→ 识图
    （实测 3 个：`doubao/auto`、`doubao/0`、`doubao/3`），其余豆包模型仅文本。
    实测 `seed-2-2-preview` 也能读图，但 DSH 当前未把它列入识图集合，这里按 DSH 口径保守标记。
  - 其他桥：上游没给识图声明的保持不带。
- **图片请求实测（2026-12-19）**：OpenAI `image_url` data URL 经 `/v1/chat/completions` 发给
  `dumate/qwen4-max`、`workbuddy/hy4flash`、`doubao/seed-2-2-preview` 均返回 200 并正确识别
  红色图片。（2026-12-29 起改为统一媒体接口：hub 按适配器声明的 `media` 能力校验/裁剪，
  不再无条件透传上游；见「媒体输入统一接口」。）
- **刻意不搬 DSH 的浏览器身份/relay/风控**：DSH 是浏览器扫码登录，凭据和浏览器指纹身份
  （aid/device_id/UA）绑定；hub 用的是豆包桌面客户端导入的登录态，身份是桌面端那一套。
  两者不是一套会话，硬套 DSH 浏览器身份会与导入 Cookie 的身份不匹配，还引入浏览器依赖；hub 用
  桌面身份实测额度/模型/对话/读图/工具/生图均正常。relay 与 DSH 自身风控熔断也属于浏览器登录
  路线，不适用 hub。以后如出现针对 hub 桌面临路的风控，再按 hub 自己的链路处理。
- **搭子官方请求头**：`X-Dumate-Prd-Source: personal` + 真实 `X-Dumate-Device-Id`
  （读 `qianfan_desk_xdg/data/sts/device_id.json`，读不到就不发、不编造）；`/models` 也带。
- **搭子积分/签到客户端版本头**：签到与抽奖读取本机 `%APPDATA%\qianfan-desktop-app\app.json`
  的客户端版本（读不到回退 `1.0.102.652`），发送 `dumate-version` 和桌面客户端头。
  2026-12-22 实测：无版本/旧版本调用签到接口会返回 `code 410105`「您当前版本无法参加此活动，
  请更新成最新版本」；修复后签到成功。
- **`/v1/models` 缓存与并发**：5 分钟缓存、并发拉取、单桥 2.5 秒超时；失败保留旧缓存、60 秒后重试。
  实测首次约 1.7 秒，命中缓存约 6 毫秒（ISWFA 侧 `probe_models` 超时只有 4 秒）。
- **请求参数透传**：`/v1/chat/completions` 现在透传 `temperature` / `top_p` / `max_tokens` /
  `tools` / `tool_choice`；Loomy/豆包/WorkBuddy 透传 `reasoning_effort`（WorkBuddy 未传时用
  `defaultThinkingEfforts` 的默认档；搭子不接收 reasoning_effort，走 `autoLevels`）。
  **豆包不传 `temperature`/`max_tokens` 是刻意的对齐**：核对 DSH doubao-plus 的
  `buildChatBody` 也没有这两个字段（它的 provider `maxTokens` 只用于上下文预算，不上线）；
  要限制豆包输出得用豆包原生参数，不凭空造字段。`max_tokens` 完全由调用方决定，hub 不设死值、也不强制放大；
  注意 Loomy 的推理 token 也计入 `max_tokens`（测试中 32 会被推理吃满导致 content 为空，512/600 有正文，
  这是上游模型行为，DSH 插件同样由调用方/模型输出上限决定）。错误响应改为 OpenAI 风格
  `{"error":{"message","type"}}`。
- **429 冷却**：
  - 搭子：按「账号 + 模型」记冷却；解析 `Guard-Retry-After-Ms` 优先、退化 `Retry-After`；冷却期内直接本地报错、不再打上游；
  - Loomy：按「账号 + 路径 + 模型」记冷却；解析同样头；上游没给恢复时间时本地保守冷却 60 秒，并在文案里注明是本地冷却；
  - 两个桥的冷却互不影响其它模型/账号；错误文案带错误码与预计/本地恢复时间。
- **抽奖每日占位（搭子）**：同一账号北京时间每天只放行一次抽奖 POST；并发/重复调用直接返回 skipped。
- **自动签到/自动抽奖重做**：按账号记 `done` 集合（持久化在 `hub-automation.json`）；只对此刻已登录的桥执行，
  未就绪就跳过下个 tick 重试；失败账号不记完成、10 分钟后重试；tick 用 TryLock、手动 `run` 用互斥，
  不会并发重复；手动执行同样受每日 done 约束。
- **启动更稳**：四个桥并发 start、每桥独立 60 秒超时（以前串行共用一个 60 秒 ctx，一个慢桥会拖垮后面的）；
  `http.Server` 加 ReadHeaderTimeout 10s / ReadTimeout 30s / IdleTimeout 120s；chat body 上限 8 MiB。
- **Windows 看门狗修复**：实测父进程退出后 `os.Getppid()` 不变（旧实现失效、会留孤儿 hub）；改成
  `FindProcess(parent).Wait()` 监听父进程句柄；实测父进程退出后 hub 自动退出。
- **`.gitignore` 修正**：原来裸 `hub` 规则把整个 `cmd/hub/` 源码目录也忽略了（入口文件一直没入库）；
  改成 `/hub`，并补入 `cmd/hub/`。
- **`/v1/credits`**：并行查各桥额度、只查已登录桥、8 秒总超时（豆包 Quota 现在会真实打上游）。
- **新增回归测试** `adapters/hub_helpers_test.go`、`doubaolib/doubao/client_models_test.go`、
  `doubaolib/doubao/task_mode_test.go`、`doubaolib/workturn/dsh_task_test.go`、`adapters/doubao_tools_test.go`、
  `adapters/doubao_settings_test.go`、`adapters/doubao_stats_test.go`、`cmd/hub/main_test.go`：
  倍率字符串解析、Retry-After 头解析、参数透传 body、搭子抽奖每日占位、Loomy 冷却按账号+模型隔离、
  brief_list 顺序/过滤/档位、额度窗口归一化与耗尽判断、豆包推理档位映射、生图 prompt 组装、
  工具围栏解析/Schema 校验、任务 general_task_param 与项目字段请求体、`.sessions` bookkeeping
  落盘与路径逃逸拒绝、豆包 token 估算、usage 结构与 TPS 响应头、设置读写/模型过滤、统计计数、
  生图落盘文件名与内容、单实例锁互斥、API token 中间件等。

**明确不搬（hub 不需要，非缺口）**：
- DSH 浏览器身份 / relay / 风控：桌面端登录态与浏览器登录态不同源（详见上）；
- LevelDB/IndexedDB 菜单兜底：那是浏览器登录且缺桌面端 Preferences 时的路径；hub 是桌面端登录，
  已有 Preferences → HTTP brief_list → 静态表；
- 任务通道非 bookkeeping 命令到 DSH 工具的映射：DSH 宿主工具不是 hub 的契约；hub 用 OpenAI
  `tools` + 工具模拟，任务通道只做 `.sessions` bookkeeping，其余按 DSH 语义回
  `LOCAL_EXECUTION_UNAVAILABLE`。

**真正剩余的**：自动抽奖尚未做真实 POST 验证（避免消耗抽奖次数）；当前有意只做非流式
（宿主都是非流式，若需要 SSE 再单独实现）。

---

## 🔗 相关地址

| 渠道 | 地址 |
|---|---|
| **官网作品页**（含四桥架构图与说明） | https://www.dabangui.com/app/ai-hub/ |
| **GitHub 源码** | https://github.com/iswfa/ai-hub |
| **作者官网** | https://dabangui.com |

> 本仓库只发布源码，不附编译产物。`go build -trimpath -ldflags="-s -w" -o hub.exe ./cmd/hub` 自行构建。
> 第三方组件许可证与致谢见 [`THIRD-PARTY-NOTICES.md`](THIRD-PARTY-NOTICES.md)。

## 👤 作者

**李星星**

- 抖音：`103991452`
- 官网：[dabangui.com](https://dabangui.com)

## 📄 许可协议

MIT License © 2026 李星星（本组件）；并入的 `doubaolib/` 原始部分仍受 Apache-2.0 约束，见 [`LICENSE`](LICENSE) 与 [`THIRD-PARTY-NOTICES.md`](THIRD-PARTY-NOTICES.md)。
