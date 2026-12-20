# OpenWrt package

The IPK contains the gateway binary, a procd service, and the LuCI configuration page at **Services → AI Gateway**. It targets OpenWrt releases and derivatives that use `opkg` and provide LuCI and ucode (for example, OpenWrt 24.10).

## Download and install v1.1.9

Run `opkg print-architecture` on the router and choose the matching IPK from the [v1.1.9 release](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/tag/v1.1.9):

- [`aarch64_cortex-a53`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.9/luci-app-aigateway_1.1.9_aarch64_cortex-a53.ipk)
- [`aarch64_cortex-a72`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.9/luci-app-aigateway_1.1.9_aarch64_cortex-a72.ipk)
- [`aarch64_generic`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.9/luci-app-aigateway_1.1.9_aarch64_generic.ipk)
- [`x86_64`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.9/luci-app-aigateway_1.1.9_x86_64.ipk)

If the IPK is unavailable, build it locally as described below. Upload the package from LuCI’s software page or copy it to `/tmp/` on the router and install over SSH (substitute your actual filename):

```sh
opkg update
opkg install /tmp/luci-app-aigateway_1.1.9_aarch64_generic.ipk
```

## Upgrade from v1.1.x

1. Stop the service with `/etc/init.d/aigateway stop`. Back up `/etc/config/aigateway` and the entire `/etc/aigateway/` directory to a protected location.
2. Install the matching new IPK over the existing package as shown above. Review the LuCI settings and run `/etc/init.d/aigateway restart`.
3. Request `/v1/models` with an existing downstream key and check usage and logs in the administration console. The conversation secret vault is off by default. See the [main README](../README.md) for notes on older releases.

## Build locally

From the repository root, use Python 3 and Go 1.24 or newer. Set `--arch` to the value reported by `opkg print-architecture` on the target and pass `--version 1.1.9` explicitly. To build all four release variants:

```sh
for arch in aarch64_cortex-a53 aarch64_cortex-a72 aarch64_generic x86_64; do
  python3 openwrt/build-ipk.py --arch "$arch" --version 1.1.9 || exit 1
done
```

The package is written to `openwrt/dist/`. The builder accepts `--version`, `--output-dir`, and `--binary`. A binary supplied via `--binary` must be a statically linked Linux executable built for the target CPU. If building from Go yourself, use `CGO_ENABLED=0` and embed time zone data with `-tags=timetzdata`.

> **Known limitation:** Agent/MCP tool calls from the conversation secret vault are currently unavailable.

## Configure in LuCI

Set and confirm the management password, then enable the gateway and choose **Save & Apply**. The API uses port `8317` and management uses port `8318` by default. Both listeners start on router loopback. Set a listener to a trusted LAN address to reach it directly from other devices. The management listener uses HTTPS when both certificate and private key paths are provided. The package adds no firewall rules.

The bind settings and time zone are saved in `/etc/config/aigateway`. The daemon stores its private state in `/etc/aigateway`. Password changes take effect immediately and invalidate existing gateway administration sessions.

The optional LuCI log age and size fields override their corresponding console settings. Leave those LuCI fields blank to inherit the console values. Set the LuCI age to `0` to disable age-based pruning. These fields do not control vault retention.

## Conversation secret vault

Configure the vault in the gateway console under **会话密钥保险库**, not in LuCI. It is globally off by default. Each downstream Key defaults to **继承全局设置** (Inherit) and can be set to **开启** (On) or **关闭** (Off) in **保险库模式**. A global Off disables redaction for all Keys, including Keys set to On. **保留天数** defaults to a rolling 7 days from the mapping’s last successful use and accepts 1–3650 days.

Redaction is best effort and prioritizes forwarding the request: values are replaced only when matched and successfully stored as mappings; other content, including an affected item when processing or storage fails, can go upstream unchanged. `<secret>...</secret>` explicitly marks a value for the same treatment; there is no separate strict mode. Do not send data that must stay private: redaction does not guarantee against disclosure. For setup and response restoration details, see the [main README](../README.md).
