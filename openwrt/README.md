# OpenWrt package

The IPK contains the gateway binary, a procd service, and the LuCI configuration page at **Services → AI Gateway**. It targets OpenWrt releases and derivatives that use `opkg` and provide LuCI and ucode (for example, OpenWrt 24.10).

## Install v1.1.10

Run `opkg print-architecture` on the router and choose the matching IPK from the [v1.1.10 release](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/tag/v1.1.10), or build it locally as described below:

- [`aarch64_cortex-a53`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.10/luci-app-aigateway_1.1.10_aarch64_cortex-a53.ipk)
- [`aarch64_cortex-a72`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.10/luci-app-aigateway_1.1.10_aarch64_cortex-a72.ipk)
- [`aarch64_generic`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.10/luci-app-aigateway_1.1.10_aarch64_generic.ipk)
- [`x86_64`](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases/download/v1.1.10/luci-app-aigateway_1.1.10_x86_64.ipk)

Upload the IPK from LuCI’s software page or copy it to `/tmp/` on the router and install over SSH (substitute your actual architecture):

```sh
opkg update
opkg install /tmp/luci-app-aigateway_1.1.10_aarch64_generic.ipk
```

## Upgrade from v1.1.x

1. Stop the service with `/etc/init.d/aigateway stop`. Back up `/etc/config/aigateway` and the entire `/etc/aigateway/` directory to a protected location.
2. Install the matching new IPK over the existing package as shown above. Review the LuCI settings and run `/etc/init.d/aigateway restart`.
3. Request `/v1/models` with an existing downstream key and check usage and logs in the administration console. See the [main README](../README.md) for notes on older releases.

> **Conversation secret vault removed:** Vault redaction no longer runs. Do not rely on it to protect sensitive request content. Existing encrypted vault files on the router are left untouched: they are not opened or automatically deleted.

## Build locally (optional)

From the repository root, use Python 3 and Go 1.24 or newer. Set `--arch` to the value reported by `opkg print-architecture` on the target and pass `--version 1.1.10` explicitly. To build all four package variants:

```sh
for arch in aarch64_cortex-a53 aarch64_cortex-a72 aarch64_generic x86_64; do
  python3 openwrt/build-ipk.py --arch "$arch" --version 1.1.10 || exit 1
done
```

The package is written to `openwrt/dist/`. The builder accepts `--version`, `--output-dir`, and `--binary`. A binary supplied via `--binary` must be a statically linked Linux executable built for the target CPU. If building from Go yourself, use `CGO_ENABLED=0` and embed time zone data with `-tags=timetzdata`.

## Configure in LuCI

Set and confirm the management password, then enable the gateway and choose **Save & Apply**. The API uses port `8317` and management uses port `8318` by default. Both listeners start on router loopback. Set a listener to a trusted LAN address to reach it directly from other devices. The management listener uses HTTPS when both certificate and private key paths are provided. The package adds no firewall rules.

The bind settings and time zone are saved in `/etc/config/aigateway`. The daemon stores its private state in `/etc/aigateway`. Password changes take effect immediately and invalidate existing gateway administration sessions.

The optional LuCI log age and size fields override their corresponding console settings. Leave those LuCI fields blank to inherit the console values. Set the LuCI age to `0` to disable age-based pruning.

## Upstream channels and fallback

Upstream channels are enabled by default. If the primary channel is disabled, the gateway skips it and checks the ordered fallback list configured on the channel circuit breaker page. Disabled fallback channels are also skipped. Model usage counts toward the route that actually served the request, including when it is a fallback.
