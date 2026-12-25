# OpenWrt AI Gateway / OpenWrt AI 网关

**Language / 语言:** [简体中文](#简体中文) | [English](#english)

---

## 简体中文

OpenWrt AI Gateway 是面向 OpenWrt 24.10 及兼容 `opkg` 系统的 AI API 网关。通过 LuCI 管理上游渠道、模型路由和下游密钥，为局域网客户端提供统一的 AI API 接入地址。

> **版本与开源说明：** 本项目自 **1.0.0** 版本起以 **GNU GPL v3.0 或更高版本**开源。详见仓库中的 `LICENSE`。

### v1.1.11 更新

- 新装默认允许 `16` 路并发。升级保留已保存的并发值，可在「设置 → 请求并发」调整。该页面也显示实时在途数和自进程启动以来的并发拒绝数。
- 并发超限仍返回 HTTP `429`，每次拒绝都会计数。每个一秒窗口最多保留 `4` 条并发拒绝明细，计数随服务重启归零。登录后访问 `GET /api/admin/concurrency` 可进一步查看额度等锁和计量写事务的样本数、累计耗时和最大耗时，时间单位为纳秒。
- SSE 复用小帧缓冲，减少流式转发时的分配。

### v1.1.10 更新

- **开关化状态显示**：下游密钥、模型路由和上游渠道的状态列改用小开关，不再显示「启用／停用」文字；保存中和保存失败仍有提示。
- **下游密钥列表与编辑**：隐藏密钥 ID 列，模型白名单过长时单行省略（悬停可查看完整内容）；编辑时不再显示启用复选框，原「停用」按钮改为「删除」。删除后密钥失效，已有请求日志和用量记录保留。
- **上游渠道开关与兜底**：上游渠道默认启用。主渠道停用时不向该渠道发送请求，而是按「渠道熔断」页配置的顺序选择可用的备选模型；停用的备选渠道也会被跳过。模型用量归到实际执行请求的路由，而不是原请求的主路由。
- **移除会话密钥保险库**：请求不再经过保险库脱敏，请勿依赖该功能保护敏感内容。路由器上已有的加密保险库文件会原样保留，不会被打开或自动删除。
- **请求体大小可调**：在控制台「设置 → 请求体大小」调整，默认 `16 MiB`。填 `0` 不设网关上限。保存后立即应用到新请求，超限返回 HTTP `413`。放宽或取消限制会增加路由器内存压力。

### v1.1.9 更新

- **控制台改版**：概览和用量统计改用密钥、模型 Token 折线图，移除柱状图和饼状图；悬停显示附近曲线与精确 Token 用量，用量页支持按模型筛密钥、按密钥筛模型。移除右侧栏，调整左侧导航和渠道列表布局。
- **小时用量**：1–3 天按小时展示，超过 3 天按日展示；缺失小时明细会在启动和查询时自动从可核对的本地请求日志补录，不修改日汇总或配额。

### v1.1.7 更新

- **限额 Key 支持并发**：请求发往上游之前，原子检查已结算用量与在途预扣；剩余额度不足时返回 HTTP `429`。请求结束后按上游报告的实际 Token 结算并释放预扣；无用量数据时只释放预扣。全局并发设置不变。
- **预扣不是硬上限**：预扣按请求体字节数与输出上限估算，未指定输出上限时按 `1024` 预留输出 Token。实际用量超过估算时，累计用量仍可能超过额度。
- **Gemini → Responses 排查**：`thinkingLevel: "LOW"` 默认转为 `reasoning.effort: "low"`，而 `thinkingBudget: -1` 在默认策略下省略等级。如果客户端选了 `low`，日志却显示「动态预算 (-1)」，请检查客户端实际请求；它可能把自定义模型 ID 回退到了动态预算。上游返回等级不等于网关发出的等级。

### v1.1.6 更新

- Claude Code 的 Anthropic 请求转换到其他协议时，省略 `context_management`、`mcp_servers`、`container` 和 `betas`，避免这些 Anthropic 专用选项触发 HTTP 400。Anthropic 原生转发继续保留这些字段。
- 管理控制台的「异常日志」记录上游故障和网关拒绝的下游请求，支持按来源筛选。下游异常保留 HTTP 状态、失败阶段和摘要，不保存请求正文或凭证。原有记录、存储设置及 NDJSON 导入仍可用。

### v1.1.5 更新

- **思考预算与等级兼容**：Anthropic 客户端在 `thinking.type` 为 `enabled` 时，如果 `budget_tokens` 缺失、为 `null` 或为 `0`，改用 `output_config.effort` 确定等级，不再返回 HTTP 400。有效正整数预算仍然优先；预算与等级同时出现时按预算处理，不再报「不能同时使用」。目标为 OpenAI Chat 或 Responses 时照常转换为思考等级。
- **跨协议历史思考块**：把 Anthropic `/v1/messages` 请求转换为 OpenAI Chat、Responses 等协议时，历史 assistant 消息里由上游签名、只对 Anthropic 有效的 `thinking` 与 `redacted_thinking` 块会被过滤。修复此前出现的 `cannot translate content type thinking between these protocols`。可见正文与工具调用、工具结果完整保留；过滤后变成空白的 assistant 轮次会被移除。同协议转发不做该过滤，Anthropic 到 Anthropic 的请求与原请求保持一致。
- **兜底模型排序界面**：渠道熔断页的备选模型列表移除拖动排序，只保留右侧对齐的「上移」「下移」按钮，顺序即兜底选用顺序；「移除」按钮保留，首项禁用「上移」，末项禁用「下移」。模型名较长时可以换行，按钮文字保持单行。

### v1.1.4 更新

- **渠道熔断**：侧边栏新增「渠道熔断」页。某渠道连续失败达到阈值（默认 `3` 次）后熔断该渠道，熔断时长可设（默认 `60` 秒）。冷却结束只放行一个探测请求，成功即恢复，失败则重新熔断。计数只统计上游故障：连接失败、等待超时、`5xx`、`429`、`408`、事件流中断或非法响应；下游自行取消和 `4xx` 请求不计入。
- **备选模型兜底**：在熔断页底部选择模型后点「添加」逐条加入备选列表，用「上移」「下移」调整优先级（v1.1.5 起不再支持拖动），顺序即选用顺序。主渠道熔断期间，后续请求按顺序选用第一个未熔断、已启用且支持该请求所需能力的备选模型；全部不可用时立即返回 `503`（错误码 `circuit_open`）。已经发出或已经失败的请求不会被重放，避免重复生成或重复计费。配置备选模型即视为管理员明确授权：熔断期间这些模型无需再通过下游密钥的模型白名单校验，因此请只为确实希望公开兜底的模型配置该列表。被兜底的请求会在响应头 `X-AIGateway-Fallback-Model` 标注实际使用的模型，并在请求日志的渠道列显示备选渠道。
- **熔断记录**：记录熔断渠道、触发原因、熔断与冷却结束时间、熔断期间请求数、被拦截请求数，以及各备选模型实际接收的请求数。熔断历史写入 `/etc/aigateway/circuit-history.json`，重启后保留最近 128 条。
- **上游阶段超时**：新增等待响应头 `90` 秒、等待首个 SSE 事件 `90` 秒、响应体空闲 `60` 秒三类超时。此前只覆盖响应头（`75` 秒）和整请求 `6` 分钟，上游卡在写请求体、连接排队或事件流静默时，重试会长时间挂起直到客户端放弃。
- **全局并发可调**：设置页新增「全局并发数」，默认 `8`，填 `0` 表示不限，正整数不设上限。保存后对新请求立即生效，降低并发数不会中断进行中的请求。同时移除上游每主机固定 `8` 条连接的限制，改由全局并发数控制。

### v1.1.3 更新

- **数字预算换算**：在 **思考等级映射 → 数字预算换算** 可自定义 token 分段和预算占输出上限的比例门槛，并选择比例从哪个基准等级开始生效。目标为 OpenAI Chat 或 Responses 时，数字预算先归成源协议自己的思考等级，再查思考等级映射表得到目标等级，因此已有的自定义映射继续生效。Anthropic 和 Gemini 作为目标时仍保留精确预算。
- **默认规则**：默认按 `1024 / 2048 / 8192 / 16384 / 32768` 的含上限分段选择 `minimal / low / medium / high / xhigh`，更大的预算归为 `max`。基准档至少为 `medium` 且源请求指定了正数输出上限时，占比达到 `10% / 25% / 50% / 75% / 90%` 会分别把等级抬到 `low / medium / high / xhigh / max`。比例只升不降。Anthropic 源预算最低归为 `low`。
- **Gemini 动态预算**：`thinkingBudget:-1` 默认按 `native` 处理，OpenAI 请求省略思考等级，Anthropic 请求发送 `adaptive`，Gemini 请求保留 `-1`。也可改为固定等级或拒绝跨协议的自动预算。目标为 Gemini 时等级最高为 `xhigh`。
- **Gemini 不再出现 `max`**：思考等级映射页的 Gemini 来源行和目标选项最高只到 `xhigh`。旧配置中 Gemini 来源的 `max` 规则会迁移到 `xhigh`，已有 `xhigh` 规则优先。
- **请求明细**：记录原始预算、预算占最大输出比例和换算后的档位，NDJSON 导出同步带上这些字段。关闭换算开关可恢复数字预算转 OpenAI 时返回 HTTP 400 的行为。
- **界面调整**：请求日志页移除导出与离线分析入口，两类日志的导出和离线分析统一在 **设置 → 日志导出与分析**。

### v1.1.2 更新

- **上游异常独立记录**：请求日志只保留请求本身的结果和实际上游 HTTP 状态（成功时为 `200`），不包含上游异常细节。新增「上游异常日志」页，独立记录失败阶段、上游状态码、上游请求 ID、响应类型、上游主机和模型，并最多保存 64 KiB 的响应体或失败的 SSE 帧；已知渠道凭证会被脱敏，超长内容会标记截断。
- **异常日志独立保留**：上游异常日志使用独立的滚动存储上限，默认 `8 MiB`，与请求日志一样接受字节数或 `K`、`M`、`G` 后缀（不区分大小写）。即使对应的请求明细已被清理，异常记录仍可按自己的上限保留。
- **上游失败封装**：上游失败不再原样透传给下游，而是按下游协议封装为 HTTP `502`（错误码 `upstream_error`）。SSE 尚未开始时返回协议的 JSON 错误；SSE 已开始后，使用该协议的流错误格式返回，并保留真实的上游 HTTP 状态供日志记录。
- **日志导出与分析集中管理**：请求日志和上游异常日志的导出、离线分析统一放到 **设置 → 日志导出与分析**，两类日志各一行，每行包含导出和离线分析两个按钮。离线分析支持合并多份 NDJSON 并自动去重，异常视图可按渠道、上游状态码和失败阶段汇总。
- **界面调整**：上述按钮统一为等宽等高、文字居中。

### v1.1.1 更新

- **模型路由**：手动新增模型路由时，选择上游渠道会自动扫描并按渠道联想模型，也可继续手动填写。
- **思考等级**：跨协议默认保留目标协议支持的同名等级。Anthropic 没有 `minimal`，默认用 `low`；Gemini 有 `XHIGH`、没有 `MAX`，因此 `xhigh` 和 `max` 都默认映射到 `XHIGH`。已保存的覆盖优先；具体模型支持情况可能不同。
- **请求明细**：上游思考等级只取上游 JSON 响应或 SSE 中明确返回的等级。没有该字段时显示「未报告」，不会用发出的参数或思考 Token 数补填。升级前记下的发出等级不显示为上游返回等级。
- **下游密钥**：额度可填写 `M`、`B`、`T`，例如 `1.5B`，并可单独重置额度计数。新增、编辑表单的保存和取消在顶部，启用开关位于名称下方；模型候选列表最多显示 10 条并独立滚动，已勾选模型排在前面，勾选「允许访问所有模型」后隐藏列表。
- **全局 IP 黑白名单**：在侧边栏「IP 黑白名单」配置，支持多条 IPv4、IPv6、CIDR。黑名单与白名单独立保存，切换模式不清空条目；列表可搜索、查看地址范围、勾选启停，并对搜索结果全选或全不选。默认关闭。
- **密钥 IP 黑白名单**：在密钥表单底部配置，默认关闭并继承全局规则。启用后，该密钥的 IP 判定只由自身规则决定，优先级高于全局：密钥白名单可放行被全局黑名单拒绝的 IP，密钥黑名单也可拒绝被全局白名单放行的 IP。

### v1.1.0 更新

- **缓存 Token 与请求明细**：用量视图显示上游报告的缓存输入 Token。请求明细还可查看命中的上游渠道，以及下游请求的思考等级和上游思考等级信息。上游未报告缓存数据时，该值为未知。
- **日志保留、NDJSON 导出与本地分析**：可设置保留天数和容量，导出当前保留的请求明细，并在浏览器内合并分析多份导出文件。

### 下载与安装（OpenWrt IPK / opkg）

1. 请从 [v1.1.11 发布页](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/tag/v1.1.11) 下载与设备软件包架构匹配的 `luci-app-aigateway_1.1.11` IPK，或在本地按下方步骤从源码构建。
2. 在 LuCI 的软件包页面上传安装，或通过 SSH 执行：

   ```sh
   # 示例（aarch64_cortex-a53）；请替换为实际架构。
   opkg update
   opkg install /tmp/luci-app-aigateway_1.1.11_aarch64_cortex-a53.ipk
   ```

3. 安装后进入 **服务 → AI Gateway**，设置管理密码、启用服务并保存应用。

安装包包含 AI Gateway 服务和 LuCI 配置界面，适用于使用 `opkg`、LuCI 与 ucode 的 OpenWrt 发行版（例如 OpenWrt 24.10）。请按设备执行 `opkg print-architecture` 确认架构，不要仅根据 CPU 名称猜选。

### 从 v1.1.x 升级到 1.1.11

1. 执行 `/etc/init.d/aigateway stop`，再备份 `/etc/config/aigateway` 与整个 `/etc/aigateway/`。后者包含渠道、密钥配置及 `usage.db` 用量数据库。将备份保存到受保护的位置。
2. 用上述 `opkg install /tmp/…ipk` 命令直接安装匹配架构的新包。安装后检查 LuCI 设置并执行 `/etc/init.d/aigateway restart`。
3. 用已有下游 Key 请求 `/v1/models`，确认模型列表正常，再检查控制台中的用量和日志。
4. 从 v1.1.3 直接升级时，熔断功能默认启用（连续 `3` 次失败、熔断 `60` 秒），渠道需要手动配置备选模型后才会在熔断期间兜底，否则请求会收到 `503 circuit_open`。升级后建议先在「渠道熔断」页确认阈值和备选列表。新装全局并发默认 `16`，升级保留已保存的并发值，可在「设置 → 请求并发」调整。熔断历史保存在 `/etc/aigateway/circuit-history.json`，配置和熔断历史在升级中保留。
5. 如果此前使用保险库，升级后请先在客户端移除请求中的敏感内容，再恢复发送。旧加密保险库文件不会被打开或自动删除。若从 v1.1.7 之前的版本升级，可用同一个限额 Key 并发发起两条短请求，检查 v1.1.7 引入的并发与结算行为。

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

### 客户端与 curl 示例

OpenAI 兼容客户端的 Base URL 填 `http://192.168.0.1:8317/v1`。若客户端会自行附加 `/v1`、`/v1/messages` 或 `/v1beta/models/...`，请按客户端要求使用网关根地址。将 IP 换成实际 API 监听地址，将 `my-model` 换成模型路由的公开 ID，并在本地设置 `AIGW_KEY` 为下游 Key。

```sh
AIGW_URL=http://192.168.0.1:8317
curl -fsS "$AIGW_URL/v1/models" -H "Authorization: Bearer $AIGW_KEY"
curl -fsS "$AIGW_URL/v1/chat/completions" \
  -H "Authorization: Bearer $AIGW_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"my-model","messages":[{"role":"user","content":"Hello"}]}'
```

OpenAI Responses 同样使用 Bearer Key。Anthropic 客户端可使用 `x-api-key`，Gemini 客户端可使用 `x-goog-api-key`。

### 模型与密钥

保存上游渠道后，可使用 **发现模型**读取模型列表、选择要公开的模型并编辑公开 ID。保存选择时可添加所选模型；删除已配置但未选择的路由前会要求确认。模型路由支持分页、搜索和批量删除；删除路由会同步更新下游 Key 的模型白名单。

新建及轮换的下游 Key 使用 `sk-` 前缀，既有 `aigw_` Key 保持兼容。有效期留空表示长期有效；累计 Token 上限留空或设为 `0` 表示不限。达到已配置额度后，后续推理请求返回 HTTP 429。额度按上游返回的用量结算，最后一条请求可能因结算时机超过上限；上游未返回用量时无法计入。

### 用量和请求日志

- 用量可按 LuCI 时区及下游 Key 查看，支持今天、昨天、最近 7 天、最近 30 天和自定义日期范围。
- 请求明细记录来源 IP、Key ID/名称、模型、协议、状态、耗时和 Token 用量，不保存完整下游密钥。状态列中的上游状态码来自上游真实响应；上游异常的详细内容单独记录。
- 默认最多保留 7 天、1 MiB 的请求明细。最长保留天数可以留空以关闭按天清理；容量接受字节数或 `K`、`M`、`G` 后缀（不区分大小写，以 1024 为进制）。达到容量上限时逐条移除最旧的明细，为新日志腾出空间。上限按活跃请求明细计算，数据库可能保留可供后续写入复用的空间。
- **异常日志**独立于请求明细，默认上限 `8 MiB`，同样接受 `K`、`M`、`G` 后缀，并按自己的上限滚动清理。上游异常保留失败阶段、上游状态码、请求 ID、内容类型、主机和模型，以及最多 64 KiB 的响应体或失败的 SSE 帧。已知凭证会脱敏，截断会标记。下游异常记录网关拒绝请求的阶段、HTTP 状态和摘要。
- 在管理控制台的 **设置 → 日志导出与分析** 中，可以分别导出请求日志和异常日志（NDJSON），并打开对应的离线分析页面。分析页面可导入多个下载文件并自动去重，异常视图还可按来源、渠道、HTTP 状态和失败阶段汇总。导入数据保存在当前页面内存中，可以随时清除，离开页面后也会释放。
- 手动清理请求明细不会清除日用量汇总或重置密钥额度。汇总数据保留约 400 天。
- 用量按实际执行请求的路由归到对应模型；使用兜底时归到备选路由，而不是原请求的主路由。上游未提供用量时显示未知，不纳入已知 Token 合计。

### 安全提示

- 管理页面和 API 默认绑定回环地址。若将其绑定到 LAN，请限制可信客户端访问并使用强管理密码。
- 不要公开暴露管理端口或将上游密钥分享给客户端。下游 Key 应按客户端分别发放，泄露后及时轮换。
- 项目不会替你配置防火墙规则；请在路由器网络策略中自行控制访问范围。

### 架构与已知验证状态

[v1.1.11 发布页](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/tag/v1.1.11)的四种 IPK 下载入口：

- [`aarch64_cortex-a53`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.11/luci-app-aigateway_1.1.11_aarch64_cortex-a53.ipk)
- [`aarch64_cortex-a72`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.11/luci-app-aigateway_1.1.11_aarch64_cortex-a72.ipk)
- [`aarch64_generic`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.11/luci-app-aigateway_1.1.11_aarch64_generic.ipk)
- [`x86_64`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.11/luci-app-aigateway_1.1.11_x86_64.ipk)

若安装失败，请提供设备型号、`opkg print-architecture` 输出和安装日志。v1.1.11 的四种 IPK 均已交叉构建并校验 SHA-256，校验文件见发布页；尚未在路由器上实装验证。

### 故障排查

| 现象 | 检查项 |
| --- | --- |
| `opkg` 报架构或依赖不匹配 | 运行 `opkg print-architecture`，核对文件名、设备软件源和依赖 `luci-base`、`rpcd`、`ucode`、`ucode-mod-fs`、`ca-bundle`。 |
| 无法打开控制台或请求超时 | 确认已设置管理密码、启用服务并保存应用。在路由器运行 `/etc/init.d/aigateway status` 与 `logread -e aigateway`，检查绑定地址、端口、管理 TLS 文件和防火墙。 |
| HTTP 401 / 403 | `401` 检查下游 Key 是否有效、启用及到期。推理返回 `403` 时检查公开模型 ID、路由状态及 Key 的模型白名单。 |
| HTTP 429 / 502 / 503 | `429` 检查 Token 额度和全局并发数（设置页可调，`0` 为不限）。`502` 检查上游地址、网络、凭据、模型权限以及异常日志中的失败阶段。`503` 的错误码 `circuit_open`（主渠道熔断）或 `channel_disabled`（主渠道停用）表示没有可用的备选模型；请检查主渠道是否启用，并在「渠道熔断」页查看历史和备选模型列表。 |
| HTTP 413 `request_body` | 请求体超过「设置 → 请求体大小」上限（默认 `16 MiB`）。请缩小图片或附件，或调高上限／填 `0` 不设上限；放宽限制会增加路由器内存压力。 |
| 控制台日志保留设置未生效 | LuCI 非空的保留选项优先。LuCI 留空继承控制台值，保留天数设 `0` 关闭按天清理。 |

### 从源码构建和测试

需要 Go 1.24 或更新版本及 Python 3。示例：

```sh
for arch in aarch64_cortex-a53 aarch64_cortex-a72 aarch64_generic x86_64; do
  python3 openwrt/build-ipk.py --arch "$arch" --version 1.1.11 || exit 1
done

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

### What's new in v1.1.11

- New installations default to 16 concurrent requests. Upgrades keep the saved limit. **Settings → Request concurrency** shows the in-flight count and the number of requests rejected since startup.
- Requests over the limit still receive HTTP `429`. Every rejection is counted, with detailed entries limited to four per one-second window. The authenticated `GET /api/admin/concurrency` endpoint reports quota lock wait and metering transaction count, total duration, and maximum duration in nanoseconds.
- SSE forwarding reuses small frame buffers to reduce allocations.

### What's new in v1.1.10

- **Switch-based status.** Status columns for downstream keys, model routes, and upstream channels now use compact switches instead of showing "Enabled" / "Disabled" text. Saving and failure states are still indicated.
- **Downstream key list and editor.** The key ID column is hidden, long model allowlists are truncated on one row (hover to see the full list), the Enabled checkbox is removed from key editing, and the former "Disable" button is now "Delete". Deleting a key revokes it while preserving request logs and usage records.
- **Upstream channel switch and fallback.** Upstream channels are enabled by default. If the primary channel is disabled, the gateway skips it and checks the ordered fallback list configured on the channel circuit breaker page. Disabled fallback channels are also skipped. Model usage is attributed to the route that actually served the request, not the originally requested route.
- **Conversation secret vault removed.** Vault redaction no longer runs. Do not rely on it to protect sensitive request content. Existing encrypted vault files on the router are left untouched: they are not opened or automatically deleted.
- **Configurable request body size.** Go to **Settings → Request body size**. The default is `16 MiB`; use `0` to disable the gateway limit. Changes apply immediately to new requests, and oversized requests get HTTP `413`. Raising or disabling the limit increases memory pressure on the router.

### What's new in v1.1.9

- **Console refresh.** The overview and usage pages now use token line charts for keys and models, replacing bar and pie charts. Hovering shows nearby curves and exact token counts. Usage filters models by key and keys by model. The right rail is removed, with navigation and channel-list layout adjustments.
- **Hourly usage.** Ranges of 1–3 days use hourly buckets; longer ranges use daily buckets. Missing hourly detail is repaired from reconcilable local request logs at startup and on query, without changing daily totals or quotas.

### What's new in v1.1.7

- **Concurrent requests on quota-limited keys.** Before forwarding a request, the gateway atomically checks settled usage and in-flight reservations. It returns HTTP `429` if the remaining quota cannot cover the estimate. On completion, it charges actual tokens reported by the upstream and releases the reservation. When usage is unknown, it only releases the reservation. The global concurrency setting is unchanged.
- **Reservations are estimates, not hard caps.** The estimate uses the request body size and requested output limit, with a default output allowance of `1024` tokens. Actual usage can exceed the reservation and push settled usage over quota.
- **Gemini → Responses troubleshooting.** `thinkingLevel: "LOW"` maps to `reasoning.effort: "low"` by default, while `thinkingBudget: -1` omits effort under the default policy. If the client shows `low` but the request log shows a dynamic budget, check the actual client payload: a custom model ID may have triggered a fallback to dynamic budgeting. The upstream-reported effort is not the effort the gateway sent.

### What's new in v1.1.6

- When converting Claude Code requests from Anthropic to another protocol, the gateway omits `context_management`, `mcp_servers`, `container`, and `betas` to avoid HTTP 400 for these Anthropic-specific options. Native Anthropic forwarding retains the fields.
- The **Exception log** includes upstream failures and downstream requests rejected by the gateway. Filter by source in the console or offline analysis. Downstream entries contain the HTTP status, failure stage, and summary. Existing logs, retention settings, and NDJSON imports remain compatible.

### What's new in v1.1.5

- **Reasoning budget and effort compatibility.** When an Anthropic client sends `thinking.type` as `enabled` but `budget_tokens` is missing, `null`, or `0`, the gateway now uses `output_config.effort` to pick the level instead of returning HTTP 400. A valid positive budget still takes precedence, and sending both a budget and an effort is no longer rejected. OpenAI Chat and Responses targets keep converting to a reasoning level as before.
- **Historical thinking blocks across protocols.** When an Anthropic `/v1/messages` request is converted to OpenAI Chat, Responses, or another protocol, upstream-signed `thinking` and `redacted_thinking` blocks in historical assistant messages are filtered out. This fixes the `cannot translate content type thinking between these protocols` error. Visible text, tool calls, and tool results are preserved, and assistant turns left empty by the filter are dropped. Same-protocol forwarding skips the filter, so Anthropic-to-Anthropic requests match the original byte for byte.
- **Fallback ordering UI.** The fallback model list on the channel circuit breaker page no longer supports drag-and-drop reordering. Use the right-aligned **Move up** and **Move down** buttons instead; the order is the fallback routing order. **Remove** is unchanged, **Move up** is disabled for the first entry, and **Move down** is disabled for the last. Long model names wrap while button labels stay on one line.

### What's new in v1.1.4

- **Channel circuit breaker.** A new **Channel circuit breaker** page trips a channel after the configured number of consecutive failures (default `3`) and keeps it open for the configured cooldown (default `60` seconds). Once the cooldown ends, a single probe request is allowed: success closes the circuit, failure trips it again. Only upstream faults count: connection failures, response timeouts, `5xx`, `429`, `408`, broken or invalid event streams. Downstream cancellations and `4xx` responses do not count.
- **Fallback models.** Pick a model at the bottom of the page and press **Add** to append it to an ordered fallback list; use **Move up**/**Move down** to change the priority (drag-and-drop was removed in v1.1.5). While the primary channel is open, subsequent requests use the first fallback that is not tripped, is enabled, and supports the capabilities the request needs. When no fallback qualifies, the gateway fails fast with `503` (`circuit_open`). Requests already sent or already failed are never replayed, so generations and billing are not duplicated. Configuring a fallback model is explicit administrator authorization: during an outage these models are used without re-checking the downstream key's model allowlist, so only list models you are willing to expose as fallbacks. Routed requests are marked with the `X-AIGateway-Fallback-Model` response header and show the fallback channel in the request log.
- **Circuit records.** Each event stores the channel, the trigger, the open and cooldown end times, the number of requests during the outage, the number blocked, and how many requests each fallback model actually served. History is written to `/etc/aigateway/circuit-history.json` and keeps the most recent 128 events across restarts.
- **Upstream phase timeouts.** New deadlines cover `90` seconds waiting for response headers, `90` seconds waiting for the first SSE event, and `60` seconds of response body idleness. Previously only response headers (`75` seconds) and a whole-request `6` minute limit were enforced, so retries could hang for minutes when an upstream stalled while accepting the request body or after sending headers.
- **Configurable global concurrency.** The settings page adds **Global concurrency** with a default of `8`; `0` means unlimited, and positive values have no artificial ceiling. Changes apply to new requests immediately, and lowering the value does not interrupt in-flight requests. The fixed per-host limit of `8` upstream connections is removed in favor of this setting.

### What's new in v1.1.3

- **Numeric budget conversion.** **Reasoning level mappings → Numeric budget conversion** lets you edit token bands and budget-to-output ratio thresholds, and choose the base level from which the ratio applies. For OpenAI Chat and Responses targets, a numeric budget is first normalized to the source protocol's own level, then passed through the reasoning level mapping table, so existing custom mappings keep working. Anthropic and Gemini targets keep the exact budget.
- **Default rules.** Token bands default to `1024 / 2048 / 8192 / 16384 / 32768` inclusive limits, selecting `minimal / low / medium / high / xhigh`, with larger budgets mapping to `max`. When the band is `medium` or higher and the source request sets a positive output limit, ratios of `10% / 25% / 50% / 75% / 90%` raise the level to `low / medium / high / xhigh / max`. The ratio only raises the level. Anthropic source budgets start at `low`.
- **Gemini dynamic budget.** `thinkingBudget:-1` defaults to `native`: OpenAI requests omit the effort field, Anthropic requests send `adaptive`, and Gemini requests keep `-1`. You can instead pick a fixed level or reject automatic budgets across protocols. Gemini targets are capped at `xhigh`.
- **No `max` for Gemini.** The Gemini source row and target options in the mapping page stop at `xhigh`. Old Gemini source `max` rules migrate to `xhigh`, and explicit `xhigh` rules win.
- **Request details.** The original budget, its ratio to the maximum output, and the mapped level are recorded and included in NDJSON exports. Disable the conversion switch to restore HTTP 400 when a numeric budget is sent to OpenAI.
- **UI change.** The request log page no longer carries export and offline analysis links; both log types are managed under **Settings → Log export and analysis**.

### What's new in v1.1.2

- **Separate upstream failure records.** Request logs keep the request outcome and the real upstream HTTP status (including `200` on success), without upstream exception details. A new **Upstream failure log** page records the failure stage, upstream status, upstream request ID, content type, host, and model, plus up to 64 KiB of the response body or the failed SSE frame. Known channel credentials are redacted and oversized content is marked as truncated.
- **Independent retention for failures.** Upstream failure records have their own rolling storage limit, `8 MiB` by default, and accept bytes or case-insensitive `K`, `M`, and `G` suffixes like request logs. Records remain under their own limit even when the corresponding request detail has been pruned.
- **Wrapped upstream failures.** Upstream failures are no longer passed through verbatim. They are returned to the downstream client as HTTP `502` with the `upstream_error` code, using the downstream protocol's JSON error format before SSE starts and its stream error format after SSE has started. The real upstream HTTP status is still kept for logging.
- **Log export and analysis in one place.** Export and offline analysis for both request logs and upstream failures now live under **Settings → Log export and analysis**, one row per log type with an export button and an analysis button. Offline analysis merges multiple NDJSON files with deduplication; the failure view groups records by channel, upstream status, and stage.
- **UI polish.** These buttons are equal width and height with centered labels.

### What's new in v1.1.1

- **Model routes.** When adding a route manually, selecting an upstream channel scans and suggests that channel's models; you can still enter one yourself.
- **Reasoning levels.** Cross-protocol defaults keep a supported level with the same name. Anthropic has no `minimal`, so it defaults to `low`; Gemini has `XHIGH` and no `MAX`, so `xhigh` and `max` both default to `XHIGH`. Saved overrides take precedence.
- **Request details.** The upstream reasoning level comes only from an explicit level in the upstream JSON response or SSE. Without that field it is shown as not reported; the outbound effort and thinking token counts are not substituted.
- **Downstream keys.** Quotas accept `M`, `B`, and `T` suffixes and each key's counter can be reset separately. Save and Cancel are at the top of the add/edit form, with Enabled below Name. The model list scrolls independently and shows at most 10 rows; selected models appear first, and allowing all models hides the list.
- **Global IP access lists.** Configure them from the sidebar. Blacklist and whitelist are saved separately and are not cleared when the mode changes. Entries accept IPv4, IPv6, or CIDR and support search, address ranges, per-row toggles, and select-all over the search results. The policy is off by default.
- **Key IP access lists.** Configure them at the bottom of the key form. Keys inherit the global policy by default. When active, the key's own policy decides its IP access with higher priority than the global policy: a key whitelist can admit an IP denied globally, and a key blacklist can deny an IP allowed globally.

### What's new in v1.1.0

- **Cached input tokens and request details.** The usage view shows upstream-reported cached input tokens. Request details also show the upstream channel and the reasoning levels requested downstream and sent upstream. Missing cache counts are shown as unknown.
- **Log retention, NDJSON export, and local analysis.** Configure the retention period and capacity, export the retained request details, and analyze multiple exports together in your browser.

### Download and install (OpenWrt IPK / opkg)

1. Download the `luci-app-aigateway_1.1.11` IPK matching your device’s OpenWrt package architecture from the [v1.1.11 release](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/tag/v1.1.11), or build from source as shown below.
2. Upload and install it from LuCI's software page, or run over SSH:

   ```sh
   # Example (aarch64_cortex-a53); substitute your actual architecture.
   opkg update
   opkg install /tmp/luci-app-aigateway_1.1.11_aarch64_cortex-a53.ipk
   ```

3. Open **Services → AI Gateway**, set an administration password, enable the service, and save/apply.

The package includes the gateway service and LuCI configuration interface. It is intended for OpenWrt distributions using `opkg`, LuCI, and ucode (for example, OpenWrt 24.10). Run `opkg print-architecture` on your router to identify the correct package; do not choose based on the CPU name alone.

### Upgrade from v1.1.x to 1.1.11

1. Run `/etc/init.d/aigateway stop` and back up `/etc/config/aigateway` and the entire `/etc/aigateway/` directory. The latter contains channel and key configuration and the `usage.db` database. Keep the backup in a protected location.
2. Install the new IPK for your architecture with `opkg install` as shown above. Review the LuCI settings and run `/etc/init.d/aigateway restart`.
3. Request `/v1/models` with an existing downstream key, then check usage and logs in the administration console.
4. When upgrading straight from v1.1.3, the circuit breaker is enabled by default (trip after `3` consecutive failures, `60` seconds open). Channels only fall back once you add fallback models on the circuit breaker page; otherwise requests receive `503 circuit_open`. Review the threshold and fallback list after upgrading. New installations default to `16` concurrent requests, while upgrades keep the saved limit in **Settings → Request concurrency**. Circuit history is stored in `/etc/aigateway/circuit-history.json`, and configuration and history are preserved across the upgrade.
5. If you relied on vault redaction, remove sensitive content on the client before resuming requests. Existing encrypted vault files are not opened or automatically deleted. When upgrading from a version older than v1.1.7, you can send two short requests concurrently with the same quota-limited key to check the admission and settlement behavior introduced in that release.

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

### Client setup and curl examples

Set the OpenAI-compatible client's base URL to `http://192.168.0.1:8317/v1`. If the client appends `/v1`, `/v1/messages`, or `/v1beta/models/...` itself, use the gateway root URL as required by that client. Replace the IP with your API listener address and `my-model` with the public route ID. Set `AIGW_KEY` locally to your downstream API key.

```sh
AIGW_URL=http://192.168.0.1:8317
curl -fsS "$AIGW_URL/v1/models" -H "Authorization: Bearer $AIGW_KEY"
curl -fsS "$AIGW_URL/v1/chat/completions" \
  -H "Authorization: Bearer $AIGW_KEY" -H 'Content-Type: application/json' \
  -d '{"model":"my-model","messages":[{"role":"user","content":"Hello"}]}'
```

OpenAI Responses also accepts a Bearer key. Anthropic clients can send `x-api-key`, and Gemini clients can send `x-goog-api-key`.

### Models and API keys

After saving an upstream provider, use **Discover Models** to retrieve its model list, select models to expose, and edit their public IDs. Saving selections adds selected models; the UI asks for confirmation before removing configured routes that are no longer selected. Model routes support pagination, search, and bulk deletion. Removing a route also updates downstream key model allowlists.

New and rotated downstream keys use the `sk-` prefix; existing `aigw_` keys remain compatible. Leave expiry empty for a key that does not expire. Leave the cumulative token limit empty or set it to `0` for no limit. Once a configured limit is reached, subsequent inference requests return HTTP 429. Usage is settled from upstream-reported token counts, so the final request may exceed the limit due to settlement timing. Tokens not reported by the upstream cannot be counted.

### Usage and request logs

- View usage by LuCI time zone and downstream key. Presets include today, yesterday, the last 7 days, the last 30 days, and a custom date range.
- Request details include source IP, key ID/name, model, protocol, status, duration, and token usage. Full downstream secrets are not stored in request details. The upstream status in the status column comes from the real upstream response; upstream failure details are stored separately.
- Request details default to a 7-day age limit and a 1 MiB capacity. Leave the age limit blank to disable age-based deletion. Capacity accepts bytes or case-insensitive `K`, `M`, and `G` suffixes based on powers of 1024. At capacity, the oldest log entries are removed individually to make room for new entries. The limit covers active log entries. The database may keep freed space for later writes.
- **Exception logs** roll over under their own limit, `8 MiB` by default, and accept `K`, `M`, and `G` suffixes. Upstream entries retain the stage, upstream status, request ID, content type, host, and model, plus up to 64 KiB of the response body or failed SSE frame. The gateway redacts known credentials and marks truncation. Downstream entries record the failure stage, HTTP status, and a summary of the rejection.
- Under **Settings → Log export and analysis**, export request logs and exception logs separately as NDJSON or open the matching offline analysis page. The analysis page merges and deduplicates exports and groups exceptions by source, channel, HTTP status, and stage. Imported data stays in page memory until you clear it or leave the page.
- Manually clearing request details does not clear daily usage summaries or reset key quotas. Summaries are retained for approximately 400 days.
- Usage is attributed to the model route that actually served the request. For a fallback, it counts toward the fallback route, not the primary route. If the upstream does not report usage, it is shown as unknown and excluded from known token totals.

### Security notes

- The administration and API listeners bind to loopback by default. If you bind them to your LAN, restrict access to trusted clients and use a strong administration password.
- Do not expose the administration port publicly or share upstream credentials with clients. Issue separate downstream keys to clients and rotate compromised keys promptly.
- The project does not configure firewall rules for you; apply your own router network policies to control access.

### Architectures and test status

IPK download links for the four architectures in the [v1.1.11 release](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/tag/v1.1.11):

- [`aarch64_cortex-a53`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.11/luci-app-aigateway_1.1.11_aarch64_cortex-a53.ipk)
- [`aarch64_cortex-a72`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.11/luci-app-aigateway_1.1.11_aarch64_cortex-a72.ipk)
- [`aarch64_generic`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.11/luci-app-aigateway_1.1.11_aarch64_generic.ipk)
- [`x86_64`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.11/luci-app-aigateway_1.1.11_x86_64.ipk)

If installation fails, provide your device model, the output of `opkg print-architecture`, and the installation log. All four v1.1.11 IPKs were cross-built and their SHA-256 checksums verified. The checksum file is on the release page. Installation on a router has not been tested.

### Troubleshooting

| Symptom | What to check |
| --- | --- |
| `opkg` reports an incompatible architecture or missing dependency | Run `opkg print-architecture`. Check the IPK filename, your device's package feeds, and the dependencies `luci-base`, `rpcd`, `ucode`, `ucode-mod-fs`, and `ca-bundle`. |
| Console unreachable or API requests time out | Set the administration password, enable the service, and save/apply. On the router, run `/etc/init.d/aigateway status` and `logread -e aigateway`. Check bind addresses, ports, management TLS files, and firewall rules. |
| HTTP 401 / 403 | For `401`, check whether the downstream key is valid, enabled, and unexpired. For inference `403`, check the public model ID, route status, and key allowlist. |
| HTTP 429 / 502 / 503 | For `429`, check the token quota and the global concurrency limit (configurable in settings, `0` means unlimited). For `502`, check the upstream URL, connectivity, credentials, model permissions, and the failure stage in the upstream error log. A `503` with `circuit_open` (primary circuit open) or `channel_disabled` (primary disabled) means no fallback model was eligible; check whether the primary channel is enabled and review the history and fallback list on the channel circuit breaker page. |
| HTTP 413 `request_body` | The request body exceeded **Settings → Request body size** (`16 MiB` by default). Reduce image/attachment size or raise the limit / set `0` for no limit. Raising it increases memory pressure on the router. |
| Log retention differs from console settings | Nonempty LuCI retention settings take precedence. Leave the corresponding LuCI field blank to inherit the console value. Set LuCI age to `0` to disable age-based pruning. |

### Build and test from source

Requires Go 1.24 or newer and Python 3. Example commands:

```sh
for arch in aarch64_cortex-a53 aarch64_cortex-a72 aarch64_generic x86_64; do
  python3 openwrt/build-ipk.py --arch "$arch" --version 1.1.11 || exit 1
done

go test -race ./...
go vet ./...
```

Supported architectures and ELF validation rules are documented in `openwrt/build-ipk.py`. A local cross-build verifies compilation and IPK generation only; it is not a substitute for testing on the target router.

### License

Starting with version 1.0.0, this project is distributed under the [GNU General Public License v3.0 or later](LICENSE). The terms in the repository's `LICENSE` file apply.
