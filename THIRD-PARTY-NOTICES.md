# 第三方组件与致谢

本项目的若干实现来自或参考了下列开源项目。按各自许可证要求在此致谢。

---

## doubao2api

- **来源**：`yyydsz/doubao2api`
- **许可证**：Apache License 2.0（全文见 `bridges/doubao/LICENSE-doubao2api`，版权人 `Copyright 2026 Lizi`）
- **使用方式**：豆包原生协议实现（Cookie 读取、DPAPI 解密、多账号池）以 Go 源码形式并入本仓库的 `doubaolib/`，共 58 个源文件。
- **重要变更**：本仓库**不再随包分发 `doubao2api.exe`**。原 `bridges/doubao/doubao2api.exe` 已移出源码树——它是该项目的编译产物，体积 7.7 MB，且其分发应遵循上游自己的发布渠道。本项目的 `hub.exe` 单进程内含全部桥，不 spawn 子进程。

**Apache-2.0 要求的声明**：本项目对并入的 `doubaolib/` 源码所做的修改、以及基于它构建的衍生工作，均以 MIT 许可证发布；`doubaolib/` 原始部分仍受 Apache-2.0 约束。Apache-2.0 与 MIT 兼容，此处保留原始许可证全文供查阅。

---

## loomy2api

- **来源**：`loomy2api`（讯飞 Loomy 协议实现）
- **参考内容**：`adapters/loomy_constants.go` 的端点、`appid`、签名常量、设备身份默认值与兜底模型清单，均照抄该项目的 `constants.py`。
- **许可证**：未在参考范围内确认，本项目仅参考协议常量与接口形状，未复制其代码实现。若上游作者认为存在不当引用，请通过项目 issue 联系，我会立即调整。

**关于 `loomyKeyID` / `loomyKeySecret`**：这两个值是**讯飞 Loomy 官方桌面客户端内置的通用签名常量**（逆向自其安装包内的 `resources/.env.prod`），所有 Loomy 用户共用同一对，随客户端公开分发。它们**不是任何个人的账号凭据**，也不能用来换取某人的会话——只用于给「手机号登录」这一步请求做签名。因此本项目按原样保留，不做隐藏。

---

## wppconnect-wa.js

- **来源**：`wppconnect-team/wa-js`
- **版本**：v4.8.6（vendored）
- **用途**：主项目 WaLingo 的 WhatsApp Web 注入层。**不在本仓库内**，此处仅作说明。

---

## 协议常量与上游服务

`adapters/` 下的各桥实现了与下列服务的本机客户端通信：

| 桥 | 服务 | 说明 |
|---|---|---|
| `doubao` | 豆包（字节跳动） | 读取本机客户端登录态 |
| `loomy` | 讯飞 Loomy | 手机号登录换 session |
| `dumate` | 搭子（百度） | 本机 auth.json AES-GCM 解密 |
| `workbuddy` | WorkBuddy（腾讯 CodeBuddy） | 客户端浏览器授权 / atRestSecretKey 解信封 |

这些常量来自各产品**公开分发的桌面客户端**（逆向自其安装包内的配置），用于让本机已登录的账号可以被程序调用。它们不是任何个人凭据。

**本项目不绕过任何付费或鉴权机制**：每个桥都要求使用者在本机用自己的账号正常登录，hub 只是把「人工点击」变成「HTTP 调用」。

---

## 免责声明

本项目仅供个人在自己的账号与自己的设备上使用。使用者需自行遵守各上游服务的用户协议。作者不对因使用本项目导致的账号封禁、服务条款违约或其他后果承担责任。
