"""Validate and extract the complete native runtime from an OCI root filesystem."""

import io
import struct
import sys
import tarfile


def extract(source, destination, architecture):
    machine = {"x86_64": 62, "aarch64": 183}[architecture]
    names = {"runsc", "containerd-shim-runsc-v1"}
    names.update("gvisor-bin/" + name for name in (
        "checkpointgofer", "runsc-metric-server", "runsc-netgofer",
        "runsc-fd-parking", "gvisor-sentry-prewarmer",
        "gvisor-proc-umounter", "gvisor_sentry",
    ))
    binaries = {}
    with tarfile.open(source, "r:") as archive:
        for member in archive:
            path = member.name.removeprefix("./")
            if not path.startswith("usr/local/bin/") or member.isdir():
                continue
            name = path.removeprefix("usr/local/bin/")
            if name not in names or name in binaries:
                raise ValueError("Unexpected or duplicate runtime file: " + path)
            if not member.isfile() or member.mode & 0o777 != 0o755:
                raise ValueError("Runtime file must be regular and mode 0755: " + path)
            if not 64 <= member.size <= 256 * 1024 * 1024:
                raise ValueError("Invalid runtime file size: " + path)
            if sum(len(data) for data in binaries.values()) + member.size > 512 * 1024 * 1024:
                raise ValueError("Runtime bundle exceeds the extraction budget")
            with archive.extractfile(member) as stream:
                data = stream.read()
            if len(data) != member.size or data[:6] != b"\x7fELF\x02\x01":
                raise ValueError("Runtime file must be a complete little-endian ELF64: " + path)
            if struct.unpack_from("<H", data, 18)[0] != machine:
                raise ValueError("Runtime ELF architecture mismatch: " + path)
            offset = struct.unpack_from("<Q", data, 32)[0]
            entry_size, count = struct.unpack_from("<HH", data, 54)
            if entry_size != 56 or not 1 <= count <= 64 or offset + count * entry_size > len(data):
                raise ValueError("Invalid runtime ELF program headers: " + path)
            if any(struct.unpack_from("<I", data, offset + i * entry_size)[0] == 3 for i in range(count)):
                raise ValueError("Runtime ELF must not require a dynamic loader: " + path)
            binaries[name] = data
    if binaries.keys() != names:
        raise ValueError("Incomplete runtime bundle: " + ", ".join(sorted(names - binaries.keys())))
    # Validate every file before creating output; never unpack arbitrary rootfs paths.
    with open(destination, "xb") as output, tarfile.open(fileobj=output, mode="w") as archive:
        for name, data in sorted(binaries.items()):
            info = tarfile.TarInfo(name)
            info.mode, info.size = 0o755, len(data)
            archive.addfile(info, io.BytesIO(data))
    print("Verified complete native gVisor bundle:", architecture, len(binaries), "files")


if __name__ == "__main__":
    if len(sys.argv) != 4:
        raise SystemExit("usage: extract-gvisor-bundle.py ROOTFS_TAR BUNDLE_TAR x86_64|aarch64")
    extract(*sys.argv[1:])
