# OpenWrt AI Gateway / OpenWrt AI 网关

**Language / 语言:** [简体中文](#简体中文) | [English](#english)

---

## 简体中文

OpenWrt AI Gateway 是面向 OpenWrt 24.10 及兼容 `opkg` 系统的 AI API 网关。通过 LuCI 管理上游渠道、模型路由和下游密钥，为局域网客户端提供统一的 AI API 接入地址。

> **版本与开源说明：** 本项目自 **1.0.0** 版本起以 **GNU GPL v3.0 或更高版本**开源。详见仓库中的 `LICENSE`。

### 下载与安装

1. 前往 [GitHub Releases](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases) 下载与设备 CPU 架构匹配的 `luci-app-aigateway` IPK。
2. 在 LuCI 的软件包页面上传安装，或通过 SSH 执行：

   ```sh
   opkg install luci-app-aigateway_1.0.0-1_<架构>.ipk
   ```

3. 安装后进入 **服务 → AI Gateway**，设置管理密码、启用服务并保存应用。

安装包包含 AI Gateway 服务和 LuCI 配置界面，适用于使用 `opkg`、LuCI 与 ucode 的 OpenWrt 发行版（例如 OpenWrt 24.10）。**目前只有 `aarch64_cortex-a53` 架构在真实设备上完成安装和运行测试；其他架构 IPK 为交叉编译构建，尚未进行真机验证。** 请按设备执行 `opkg print-architecture` 确认架构，不要仅根据 CPU 名称猜选。

### 快速配置

1. 在 **服务 → AI Gateway** 设置并确认独立管理密码。
2. 按需配置管理/API 监听地址。默认仅监听路由器本地回环地址；要从 LAN 访问，请改为可信 LAN 地址。默认管理端口为 `8318`，API 端口为 `8317`。本项目测试设备地址为 `192.168.0.1`，你的路由器地址可能不同。
3. 启用服务并保存应用。用浏览器打开 `http://<路由器地址>:8318/`。
4. 在管理页添加上游渠道、模型映射及下游 Key。上游 Key 仅在管理页录入；下游 Key 创建或轮换时仅显示一次，请安全保存。
5. 在 AI 客户端中设置 API Base URL 和下游 Key。

若配置管理 TLS 证书及私钥，可使用 HTTPS。软件包不会自动添加防火墙规则；仅向可信网络开放管理和 API 端口。

### 支持的 API

下游请求路径：

| 协议 | 路径 |
| --- | --- |
| OpenAI Chat Completions | `POST /v1/chat/completions` |
| OpenAI Responses | `POST /v1/responses` |
| Anthropic Messages | `POST /v1/messages` |
| Gemini Developer API | `POST /v1beta/models/{model}:generateContent`、`:streamGenerateContent` |

上游渠道支持上述四种协议。同协议尽量保留原生字段；跨协议支持文本、多轮对话、函数工具调用和 SSE。思考等级的跨协议映射及可用等级取决于上游模型。Gemini 上游跨协议工具调用可在网关进程内短期保留思考签名，以继续工具调用轮次。供应商专有的服务端会话、原生搜索及其他推理状态仍应使用原生协议。

### 模型与密钥

保存上游渠道后，可使用 **发现模型**读取模型列表、选择要公开的模型并编辑公开 ID。保存选择时可添加所选模型；删除已配置但未选择的路由前会要求确认。模型路由支持分页、搜索和批量删除；删除路由会同步更新下游 Key 的模型白名单。

新建及轮换的下游 Key 使用 `sk-` 前缀，既有 `aigw_` Key 保持兼容。有效期留空表示长期有效；累计 Token 上限留空或设为 `0` 表示不限。达到已配置额度后，后续推理请求返回 HTTP 429。额度按上游返回的用量结算，最后一条请求可能因结算时机超过上限；上游未返回用量时无法计入。

### 用量和请求日志

- 用量可按 LuCI 时区及下游 Key 查看，支持今天、昨天、最近 7 天、最近 30 天和自定义日期范围。
- 请求明细记录来源 IP、Key ID/名称、模型、协议、状态、耗时和 Token 用量，不保存完整下游密钥。
- 默认自动清理 7 天前的明细；活跃明细超过 1 MiB 后优先清理较早记录，并尽量保护最近 60 分钟的记录。容量达到保护余量上限时可能暂时只累计用量，空间释放后恢复写入明细。
- 手动清理请求明细不会清除日用量汇总或重置密钥额度。汇总数据保留约 400 天。
- 用量以模型上游回报为准；上游未提供用量时显示未知，不纳入已知 Token 合计。

### 安全提示

- 管理页面和 API 默认绑定回环地址。若将其绑定到 LAN，请限制可信客户端访问并使用强管理密码。
- 不要公开暴露管理端口或将上游密钥分享给客户端。下游 Key 应按客户端分别发放，泄露后及时轮换。
- 项目不会替你配置防火墙规则；请在路由器网络策略中自行控制访问范围。

### 架构与已知验证状态

Release 提供常见 OpenWrt 架构的 IPK，包括 `aarch64_cortex-a53`、`aarch64_generic`、`aarch64_cortex-a72`、`x86_64` 等（具体以该版本 Release 附件为准）。**只有 `aarch64_cortex-a53` 已在真实 OpenWrt 设备上实测；其他架构仅确认构建产物的目标架构，未经真机安装/功能验证。** 若安装失败，请提供设备型号、`opkg print-architecture` 输出和安装日志。

### 从源码构建和测试

需要 Go 1.24 或更新版本及 Python 3。示例：

```sh
python3 openwrt/build-ipk.py --arch aarch64_cortex-a53 --version 1.0.0-1
python3 openwrt/build-ipk.py --arch x86_64 --version 1.0.0-1

go test -race ./...
go vet ./...
```

支持的架构和 ELF 校验规则见 `openwrt/build-ipk.py`。本机构建只验证交叉编译及 IPK 生成，不代表目标路由器上的真机测试。

### 许可证

自 1.0.0 版本起，本项目依据 [GNU General Public License v3.0 or later](LICENSE) 发布。许可条款以仓库 `LICENSE` 文件为准。

---

## English

OpenWrt AI Gateway is an AI API gateway for OpenWrt 24.10 and compatible `opkg` systems. Manage upstream providers, model routes, and downstream API keys through LuCI, and give your LAN clients a unified AI API endpoint.

> **Version and license:** Starting with version **1.0.0**, this project is released under the **GNU GPL, version 3 or later**. See `LICENSE` in the repository.

### Download and install

1. Download the `luci-app-aigateway` IPK for your device's OpenWrt package architecture from [GitHub Releases](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases).
2. Upload and install it from LuCI's software page, or run over SSH:

   ```sh
   opkg install luci-app-aigateway_1.0.0-1_<architecture>.ipk
   ```

3. Open **Services → AI Gateway**, set an administration password, enable the service, and save/apply.

The package includes the gateway service and LuCI configuration interface. It is intended for OpenWrt distributions using `opkg`, LuCI, and ucode (for example, OpenWrt 24.10). **Only the `aarch64_cortex-a53` package has been installed and tested on real hardware. Packages for other architectures are cross-compiled and have not been verified on physical devices.** Run `opkg print-architecture` on your router to identify the correct package; do not choose based on the CPU name alone.

### Quick setup

1. Set and confirm a dedicated administration password in **Services → AI Gateway**.
2. Configure the management/API bind addresses if needed. By default, both listeners bind to router loopback only. To access them from your LAN, bind to a trusted LAN address. The default management port is `8318`; the API port is `8317`. `192.168.0.1` is the address used by the project's test device; your router may use a different address.
3. Enable the service and save/apply. Open `http://<router-address>:8318/` in a browser.
4. Add an upstream provider, model routes, and downstream API keys in the administration page. Upstream keys are entered only in the administration page. A downstream key is shown only once when created or rotated; store it securely.
5. Configure your AI client with the API base URL and its downstream key.

HTTPS is available when a management TLS certificate and private key are configured. The package does not add firewall rules automatically. Expose management and API ports only to trusted networks.

### Supported APIs

Downstream request paths:

| Protocol | Path |
| --- | --- |
| OpenAI Chat Completions | `POST /v1/chat/completions` |
| OpenAI Responses | `POST /v1/responses` |
| Anthropic Messages | `POST /v1/messages` |
| Gemini Developer API | `POST /v1beta/models/{model}:generateContent`, `:streamGenerateContent` |

Upstream providers support the same four protocols. Native fields are preserved where possible for same-protocol requests. Cross-protocol translation supports text, multi-turn conversations, function/tool calls, and SSE. Cross-protocol reasoning-level mapping is available where supported by the upstream model. For Gemini upstreams, the gateway can temporarily retain thought signatures in process memory for subsequent cross-protocol tool-call turns. Provider-specific server-side sessions, native search, and other reasoning state still require the provider's native protocol.

### Models and API keys

After saving an upstream provider, use **Discover Models** to retrieve its model list, select models to expose, and edit their public IDs. Saving selections adds selected models; the UI asks for confirmation before removing configured routes that are no longer selected. Model routes support pagination, search, and bulk deletion. Removing a route also updates downstream key model allowlists.

New and rotated downstream keys use the `sk-` prefix; existing `aigw_` keys remain compatible. Leave expiry empty for a key that does not expire. Leave the cumulative token limit empty or set it to `0` for no limit. Once a configured limit is reached, subsequent inference requests return HTTP 429. Usage is settled from upstream-reported token counts, so the final request may exceed the limit due to settlement timing. Tokens not reported by the upstream cannot be counted.

### Usage and request logs

- View usage by LuCI time zone and downstream key. Presets include today, yesterday, the last 7 days, the last 30 days, and a custom date range.
- Request details include source IP, key ID/name, model, protocol, status, duration, and token usage. Full downstream secrets are not stored in request details.
- Details older than 7 days are removed automatically by default. When active details exceed 1 MiB, older records are preferentially removed while the most recent 60 minutes are protected where possible. At the configured safety limit, the gateway may temporarily record usage without adding request details until space is available.
- Manually clearing request details does not clear daily usage summaries or reset key quotas. Summaries are retained for approximately 400 days.
- Usage is based on upstream reports. If an upstream does not return usage, it is shown as unknown and excluded from known token totals.

### Security notes

- The administration and API listeners bind to loopback by default. If you bind them to your LAN, restrict access to trusted clients and use a strong administration password.
- Do not expose the administration port publicly or share upstream credentials with clients. Issue separate downstream keys to clients and rotate compromised keys promptly.
- The project does not configure firewall rules for you; apply your own router network policies to control access.

### Architectures and test status

Releases provide IPKs for common OpenWrt architectures, including `aarch64_cortex-a53`, `aarch64_generic`, `aarch64_cortex-a72`, and `x86_64` (see the assets attached to each release). **Only `aarch64_cortex-a53` has been tested on a real OpenWrt device. Other architectures have only been cross-compiled and had their build target checked; installation and functionality on real hardware are unverified.** If installation fails, provide your device model, the output of `opkg print-architecture`, and the installation log.

### Build and test from source

Requires Go 1.24 or newer and Python 3. Example commands:

```sh
python3 openwrt/build-ipk.py --arch aarch64_cortex-a53 --version 1.0.0-1
python3 openwrt/build-ipk.py --arch x86_64 --version 1.0.0-1

go test -race ./...
go vet ./...
```

Supported architectures and ELF validation rules are documented in `openwrt/build-ipk.py`. A local cross-build verifies compilation and IPK generation only; it is not a substitute for testing on the target router.

### License

Starting with version 1.0.0, this project is distributed under the [GNU General Public License v3.0 or later](LICENSE). The terms in the repository's `LICENSE` file apply.
