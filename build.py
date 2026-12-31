"""Build both Linux architectures and one offline installer from the same sources."""
import argparse
from dataclasses import dataclass
import gzip
import hashlib
import io
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parent
PACKAGE = "github.com/Temo456/orbitops/internal/orbitops"
DEPLOY_FILES = (
    "LICENSE-mvdan-sh.txt", "model.example.json", "nginx-orbitops.conf",
    "orbitops.service", "remote.conf", "tasks.example.json",
)
PUBLIC_PORT = 17650


@dataclass(frozen=True)
class Profile:
    name: str = "public"
    port: int = PUBLIC_PORT
    proxy_port: int = 0
    origins: str = ""

    def flags(self):
        flags = "-s -w"
        if self.name != "public":
            for key, value in (("defaultPort", self.port), ("profileName", self.name),
                               ("profilePort", self.proxy_port), ("profileOrigins", self.origins)):
                flags += f" -X {PACKAGE}.{key}={value}"
        return flags


def load_profile(name):
    # A normal release never opens a file in the local settings directory.
    if name == "public":
        return Profile()
    if not re.fullmatch(r"[a-z][a-z0-9-]{0,31}", name) or name in {
        "local", "remote", "install", "user", "data", "h", "help"
    }:
        raise ValueError("Invalid or reserved profile name")
    folder = ROOT / ".local" / name
    conf = (folder / (name + ".conf")).read_text(encoding="utf-8").strip()
    match = re.fullmatch(
        r"\[Service\]\nEnvironment=ORBITOPS_ADDR=0\.0\.0\.0:([1-9][0-9]{0,4})\n"
        r"Environment=ORBITOPS_PUBLIC_ORIGIN=([a-zA-Z0-9.,:/\[\]-]+)", conf)
    if not match or int(match[1]) > 65535:
        raise ValueError("Expected a listener and public origins in the profile")
    for origin in match[2].split(","):
        parts = urlsplit(origin)
        if (parts.scheme not in ("http", "https") or not parts.hostname or parts.path
                or parts.port == 0 or origin.endswith(":")):
            raise ValueError("Expected comma-separated HTTP(S) origins without paths")
    port = PUBLIC_PORT
    remote = folder / "remote.conf"
    if remote.is_file():
        direct = re.fullmatch(r"\[Service\]\nEnvironment=ORBITOPS_ADDR=0\.0\.0\.0:([1-9][0-9]{0,4})",
                              remote.read_text(encoding="utf-8").strip())
        if not direct or int(direct[1]) > 65535:
            raise ValueError("Invalid remote.conf")
        port = int(direct[1])
    return Profile(name, port, int(match[1]), match[2])


def compile_linux(arch, profile):
    with tempfile.TemporaryDirectory() as folder:
        binary = Path(folder) / "orbitops"
        env = dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0")
        subprocess.run(
            ["go", "build", "-trimpath", "-buildvcs=false", "-ldflags=" + profile.flags(),
             "-o", str(binary), "."], cwd=ROOT, env=env, check=True,
        )
        return binary.read_bytes()


def pack(files):
    buffer = io.BytesIO()
    with gzip.GzipFile(fileobj=buffer, mode="wb", mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w") as archive:
            for name, data in files.items():
                entry = tarfile.TarInfo(name)
                entry.size = len(data)
                entry.mode = 0o755 if name.endswith("/orbitops") else 0o644
                archive.addfile(entry, io.BytesIO(data))
    return buffer.getvalue()


def read_text(path):
    return path.read_text(encoding="utf-8").encode("utf-8")


def release_files(profile):
    # Explicit lists exclude extra local files, credentials and deployment history.
    files = {name: read_text(ROOT / name) for name in (
        "README.md", "LICENSE", "CONTRIBUTING.md", "docs/operations.md")}
    for image in ("docs/preview.png", "docs/preview-light.png"):
        files[image] = (ROOT / image).read_bytes()
    for name in DEPLOY_FILES:
        content = read_text(ROOT / "deploy" / name)
        if name in ("nginx-orbitops.conf", "remote.conf"):
            content = content.replace(f":{PUBLIC_PORT}".encode(), f":{profile.port}".encode())
        files["deploy/" + name] = content
    if profile.name != "public":
        folder = ROOT / ".local" / profile.name
        name = profile.name + ".conf"
        files["deploy/" + name] = read_text(folder / name)
        if (folder / "README.md").is_file():
            files["README.md"] = read_text(folder / "README.md")
    return files


def installer(name, profile, binaries):
    def render(template, **values):
        text = (ROOT / "packaging" / template).read_text(encoding="utf-8")
        for key, value in values.items():
            text = text.replace("@" + key + "@", str(value))
        return (text.rstrip() + "\n").encode("utf-8")

    local = profile.name == "public"
    stage = render("apply.sh", PORT=profile.port, PROFILE="local" if local else profile.name,
                   PROFILE_PORT=profile.proxy_port or profile.port,
                   PROFILE_HINT=f"已启用 {profile.name} 配置，代理目标端口为 {profile.proxy_port}。")
    payload = pack({
        "apply.sh": stage,
        "LICENSE": read_text(ROOT / "LICENSE"),
        "LICENSE-mvdan-sh.txt": read_text(ROOT / "deploy/LICENSE-mvdan-sh.txt"),
        **{"orbitops-" + arch: binary for arch, binary in binaries.items()},
    })
    header = render("installer.sh", FILE=name, DIGEST=hashlib.sha256(payload).hexdigest(),
                    DEFAULT="仅监听本机" if local else f"启用 {profile.name} 代理配置")
    start = header.count(b"\n") + 1
    return header.replace(b"@START@", str(start).encode("ascii")) + payload


def save(path, data):
    path.write_bytes(data)
    digest = hashlib.sha256(data).hexdigest()
    print(path, digest)
    return f"{digest}  {path.name}\n"


def build(profile):
    output = ROOT / "dist" / profile.name
    output.mkdir(parents=True, exist_ok=True)
    files = release_files(profile)
    binaries = {}
    sums = ""
    for arch in ("amd64", "arm64"):
        binaries[arch] = compile_linux(arch, profile)
        name = "orbitops-linux-" + arch
        items = {"orbitops": binaries[arch], **files}
        archive = pack({name + "/" + file: data for file, data in items.items()})
        sums += save(output / (name + ".tar.gz"), archive)
    name = "orbitops-install.run" if profile.name == "public" else f"orbitops-{profile.name}.run"
    run = output / name
    line = save(run, installer(name, profile, binaries))
    run.chmod(0o755)
    run.with_suffix(".run.sha256").write_bytes(line.encode("ascii"))
    (output / "SHA256SUMS").write_bytes((sums + line).encode("ascii"))


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--profile", default="public", help="named local deployment (default: public)")
    args = parser.parse_args()
    try:
        selected = load_profile(args.profile)
    except (OSError, ValueError) as exc:
        parser.error(str(exc))
    build(selected)
