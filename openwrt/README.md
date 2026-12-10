# OpenWrt package

The IPK contains the gateway binary, a procd service, and the LuCI configuration page at **Services → AI Gateway**. It targets OpenWrt releases and derivatives that use `opkg` and provide LuCI and ucode (for example, OpenWrt 24.10).

## Download

Download the IPK for your device architecture from [GitHub Releases](https://github.com/shorekeeper-blackshore/openwrt-ai-gateway/releases).

## Build locally

Use Python 3 and the Go toolchain required by the project. Obtain the package architecture from `opkg print-architecture` on the target device and supply it to the builder.

```sh
python3 openwrt/build-ipk.py --arch aarch64_generic
```

The package is written to `openwrt/dist/`. The builder accepts `--version`, `--output-dir`, and `--binary`. A binary supplied via `--binary` must be a statically linked Linux executable built for the target CPU. If building from Go yourself, use `CGO_ENABLED=0` and embed time zone data with `-tags=timetzdata`.

## Configure in LuCI

Set and confirm the management password, then enable the gateway and choose **Save & Apply**. The API uses port `8317` and management uses port `8318` by default. Both listeners start on router loopback. Set a listener to a trusted LAN address to reach it directly from other devices. The management listener uses HTTPS when both certificate and private key paths are provided. The package adds no firewall rules.

The bind settings and time zone are saved in `/etc/config/aigateway`. The daemon stores its private state in `/etc/aigateway`. Password changes take effect immediately and invalidate existing gateway administration sessions.

The optional LuCI log age and size fields override their corresponding console settings. Leave those LuCI fields blank to inherit the console values. Set the LuCI age to `0` to disable age-based pruning.
