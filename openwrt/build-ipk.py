#!/usr/bin/env python3
"""Build an opkg-compatible OpenWrt package containing the gateway and LuCI app."""

import argparse
import gzip
import io
import os
from pathlib import Path
import re
import struct
import subprocess
import tarfile
import tempfile

PACKAGE = "luci-app-aigateway"
OPENWRT = Path(__file__).resolve().parent
EXECUTABLES = {"./etc/init.d/aigateway", "./usr/libexec/rpcd/aigateway"}


def target(arch):
    """Return Go target overrides and expected (class, encoding, machine) ELF fields."""
    if arch == "x86_64":
        return {"GOARCH": "amd64", "GOAMD64": "v1"}, (2, 1, 62)
    if arch == "i386_pentium4":
        return {"GOARCH": "386", "GO386": "sse2"}, (1, 1, 3)
    if arch.startswith("aarch64_"):
        return {"GOARCH": "arm64", "GOARM64": "v8.0"}, (2, 1, 183)
    if arch.startswith("arm_cortex-a"):
        return {"GOARCH": "arm", "GOARM": "7,softfloat"}, (1, 1, 40)
    if arch.startswith(("arm_arm11", "arm_mpcore")):
        return {"GOARCH": "arm", "GOARM": "6,softfloat"}, (1, 1, 40)
    if arch.startswith(("arm_arm9", "arm_fa526", "arm_xscale")):
        return {"GOARCH": "arm", "GOARM": "5,softfloat"}, (1, 1, 40)
    if arch.startswith("mipsel_"):
        return {"GOARCH": "mipsle", "GOMIPS": "softfloat"}, (1, 1, 8)
    if arch.startswith("mips_"):
        return {"GOARCH": "mips", "GOMIPS": "softfloat"}, (1, 2, 8)
    if arch.startswith("mips64el_"):
        return {"GOARCH": "mips64le", "GOMIPS64": "softfloat"}, (2, 1, 8)
    if arch.startswith("mips64_"):
        return {"GOARCH": "mips64", "GOMIPS64": "softfloat"}, (2, 2, 8)
    if arch == "riscv64_generic":
        return {"GOARCH": "riscv64", "GORISCV64": "rva20u64"}, (2, 1, 243)
    raise ValueError(f"unsupported OpenWrt architecture: {arch}")


def verify_binary(binary, expected):
    if len(binary) < 64 or binary[:4] != b"\x7fELF" or binary[5] not in (1, 2):
        raise ValueError("gateway binary must be an ELF Linux executable")
    endian = "<" if binary[5] == 1 else ">"
    elf_type, machine = struct.unpack_from(endian + "HH", binary, 16)
    if (binary[4], binary[5], machine) != expected or elf_type not in (2, 3):
        raise ValueError("gateway binary does not match the requested ELF architecture")
    # PT_INTERP denotes an executable tied to the build system's dynamic loader.
    is_64bit = binary[4] == 2
    table = struct.unpack_from(endian + ("Q" if is_64bit else "I"), binary, 32 if is_64bit else 28)[0]
    size, count = struct.unpack_from(endian + "HH", binary, 54 if is_64bit else 42)
    if size < (56 if is_64bit else 32) or count == 0 or table + size * count > len(binary):
        raise ValueError("gateway binary has invalid ELF program headers")
    if any(struct.unpack_from(endian + "I", binary, table + index * size)[0] == 3 for index in range(count)):
        raise ValueError("gateway binary must be static (build with CGO_ENABLED=0)")


def archive(entries, epoch):
    output = io.BytesIO()
    uncompressed_size = 0
    with gzip.GzipFile(filename="", mode="wb", fileobj=output, mtime=epoch) as stream:
        with tarfile.open(fileobj=stream, mode="w|", format=tarfile.GNU_FORMAT) as tar:
            for name, (contents, mode) in entries.items():
                info = tarfile.TarInfo(name)
                info.mode = mode
                info.mtime = epoch
                if contents is None:
                    info.type = tarfile.DIRTYPE
                    tar.addfile(info)
                else:
                    info.size = len(contents)
                    tar.addfile(info, io.BytesIO(contents))
            # Match the size of the uncompressed GNU tar archive used by opkg.
            uncompressed_size = (tar.offset + 1024 + 10239) // 10240 * 10240
    return output.getvalue(), uncompressed_size


def package(binary, version, arch, epoch):
    entries = {
        "./etc/aigateway": (None, 0o700),
        "./usr/bin/aigateway": (binary, 0o755),
    }
    for path in (OPENWRT / "files").rglob("*"):
        if path.is_file():
            name = "./" + path.relative_to(OPENWRT / "files").as_posix()
            entries[name] = (path.read_bytes(), 0o755 if name in EXECUTABLES else 0o644)
    # Explicit directory modes are required for routers unpacking into an empty prefix.
    for name in tuple(entries):
        for parent in Path(name).parents:
            entries.setdefault("./" + parent.as_posix() if parent != Path(".") else ".", (None, 0o755))
    data, installed_size = archive(dict(sorted(entries.items())), epoch)

    control = (
        f"Package: {PACKAGE}\n"
        f"Version: {version}\n"
        f"Architecture: {arch}\n"
        f"Installed-Size: {installed_size}\n"
        "Depends: luci-base, rpcd, ucode, ucode-mod-fs, ca-bundle\n"
        "Section: luci\n"
        "Priority: optional\n"
        "Description: AI Gateway service and LuCI configuration\n"
    ).encode("ascii")
    control_files = {".": (None, 0o755), "./control": (control, 0o644)}
    for path in sorted((OPENWRT / "control").iterdir()):
        control_files[f"./{path.name}"] = (path.read_bytes(), 0o644 if path.name == "conffiles" else 0o755)
    metadata, _ = archive(control_files, epoch)
    return archive({
        "./debian-binary": (b"2.0\n", 0o644),
        "./data.tar.gz": (data, 0o644),
        "./control.tar.gz": (metadata, 0o644),
    }, epoch)[0]


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--arch", required=True, help="OpenWrt opkg architecture, for example aarch64_generic")
    parser.add_argument("--version", default="0.1.0-1", help="package version (default: %(default)s)")
    parser.add_argument("--binary", type=Path, help="package an existing static ELF instead of running go build")
    parser.add_argument("--output-dir", type=Path, default=OPENWRT / "dist", help="IPK output directory")
    args = parser.parse_args()
    if not re.fullmatch(r"[a-z0-9_][a-z0-9_.+-]*", args.arch):
        parser.error("invalid architecture identifier")
    if not re.fullmatch(r"[0-9][A-Za-z0-9.+~_-]*", args.version):
        parser.error("invalid package version")

    try:
        go_target, expected = target(args.arch)
        epoch = int(os.environ.get("SOURCE_DATE_EPOCH", "0"))
        if not 0 <= epoch <= 0xFFFFFFFF:
            raise ValueError("SOURCE_DATE_EPOCH is out of range")
        args.output_dir.mkdir(parents=True, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix=".build-", dir=args.output_dir) as temporary:
            staging = Path(temporary).resolve()
            if args.binary:
                binary = args.binary.read_bytes()
            else:
                executable = staging / "aigateway"
                env = dict(os.environ, GOOS="linux", CGO_ENABLED="0", **go_target)
                subprocess.run([
                    "go", "build", "-trimpath", "-buildvcs=false", "-tags=timetzdata", "-ldflags=-s -w",
                    "-o", str(executable), "./cmd/aigateway",
                ], check=True, cwd=OPENWRT.parent, env=env)
                binary = executable.read_bytes()
            verify_binary(binary, expected)
            name = f"{PACKAGE}_{args.version}_{args.arch}.ipk"
            staged_ipk = staging / name
            staged_ipk.write_bytes(package(binary, args.version, args.arch, epoch))
            output = args.output_dir / name
            staged_ipk.replace(output)
            print(output)
    except (OSError, ValueError, subprocess.CalledProcessError) as error:
        parser.exit(1, f"build-ipk: {error}\n")


if __name__ == "__main__":
    main()
