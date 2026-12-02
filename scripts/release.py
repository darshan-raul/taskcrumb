#!/usr/bin/env python3
"""Build the six portable archives and SHA-256 checksums."""
import argparse
import hashlib
import os
import plistlib
import struct
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]


def mac_bundle(binary, version):
    contents = "Task Crumb.app/Contents"
    info = binary.parent / "Info.plist"
    info.write_bytes(plistlib.dumps({
        "CFBundleExecutable": "taskcrumb", "CFBundleIdentifier": "app.taskcrumb.desktop",
        "CFBundleName": "Task Crumb", "CFBundleDisplayName": "Task Crumb",
        "CFBundlePackageType": "APPL", "CFBundleIconFile": "TaskCrumb.icns",
        "CFBundleVersion": version, "CFBundleShortVersionString": version,
        "LSMinimumSystemVersion": "12.0", "NSHighResolutionCapable": True,
    }))
    chunks = []
    for size, kind in ((128, b"ic07"), (256, b"ic08"), (512, b"ic09")):
        png = (ROOT / f"static/icons/icon-{size}.png").read_bytes()
        chunks.append(kind + struct.pack(">I", 8 + len(png)) + png)
    payload = b"".join(chunks)
    icon = binary.parent / "TaskCrumb.icns"
    icon.write_bytes(b"icns" + struct.pack(">I", 8 + len(payload)) + payload)
    return [(binary, f"{contents}/MacOS/taskcrumb"), (info, f"{contents}/Info.plist"),
            (icon, f"{contents}/Resources/TaskCrumb.icns")]


def module_notice(module, filename):
    directory = subprocess.check_output(["go", "list", "-m", "-f", "{{.Dir}}", module],
                                        cwd=ROOT, text=True).strip()
    return Path(directory) / filename


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("version")
    parser.add_argument("--output", default="dist")
    args = parser.parse_args()
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+(?:[-+.][A-Za-z0-9.+-]+)?", args.version):
        parser.error("version must be a semantic version")
    output = Path(args.output).resolve()
    output.mkdir(parents=True, exist_ok=True)
    archives = []
    with tempfile.TemporaryDirectory() as tmp:
        for os_name in ("linux", "windows", "darwin"):
            for arch in ("amd64", "arm64"):
                bundle = f"taskcrumb-{args.version}-{os_name}-{arch}"
                name = "taskcrumb.exe" if os_name == "windows" else "taskcrumb"
                binary = Path(tmp) / name
                env = dict(os.environ, GOOS=os_name, GOARCH=arch, CGO_ENABLED="0")
                flags = f"-X main.version={args.version}"
                if os_name == "windows":
                    flags += " -H=windowsgui"
                subprocess.run(
                    ["go", "build", "-trimpath", "-ldflags", flags,
                     "-o", binary, "."], cwd=ROOT, env=env, check=True,
                )
                files = mac_bundle(binary, args.version) if os_name == "darwin" else [(binary, name)]
                files.append((ROOT / "LICENSE", "LICENSE"))
                files.append((ROOT / "README.md", "README.md"))
                files.append((ROOT / "docs/board.png", "docs/board.png"))
                if os_name == "windows":
                    for module, notice, filename in (
                        ("github.com/jchv/go-webview2", "LICENSE", "WebView2-Go-LICENSE.txt"),
                        ("github.com/jchv/go-webview2", "webviewloader/sdk/LICENSE.txt", "WebView2-SDK-LICENSE.txt"),
                        ("github.com/jchv/go-winloader", "LICENSE.md", "Winloader-LICENSE.md"),
                    ):
                        files.append((module_notice(module, notice), filename))
                else:
                    files.append((module_notice("github.com/ebitengine/purego", "LICENSE"), "purego-LICENSE.txt"))
                for notice in sorted((ROOT / "static/fonts").glob("*-LICENSE.txt")):
                    files.append((notice, notice.name))
                archive = output / (bundle + (".zip" if os_name == "windows" else ".tar.gz"))
                if os_name == "windows":
                    with zipfile.ZipFile(archive, "w", zipfile.ZIP_DEFLATED) as package:
                        for source, target in files:
                            package.write(source, f"{bundle}/{target}")
                else:
                    with tarfile.open(archive, "w:gz") as package:
                        for source, target in files:
                            package.add(source, f"{bundle}/{target}")
                archives.append(archive)
                print(archive, flush=True)
    with (output / "SHA256SUMS").open("w", encoding="ascii") as checksums:
        for archive in archives:
            with archive.open("rb") as stream:
                digest = hashlib.file_digest(stream, "sha256").hexdigest()
            checksums.write(f"{digest}  {archive.name}\n")


if __name__ == "__main__":
    main()
