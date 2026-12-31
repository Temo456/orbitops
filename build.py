"""Build Linux archives and an offline installer with Go >= 1.25 and Python >= 3.9."""
import gzip
import hashlib
import io
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile

from bundle import build_installer

ROOT = Path(__file__).resolve().parent
DIST = ROOT / "dist"
DEPLOY_FILES = (
    "LICENSE-mvdan-sh.txt",
    "model.example.json",
    "nginx-orbitops.conf",
    "orbitops.service",
    "remote.conf",
    "tasks.example.json",
)


def build(arch):
    name = "orbitops-linux-" + arch
    target = DIST / (name + ".tar.gz")
    with tempfile.TemporaryDirectory() as folder:
        binary = Path(folder) / "orbitops"
        env = dict(os.environ, GOOS="linux", GOARCH=arch, CGO_ENABLED="0")
        subprocess.run(
            ["go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", str(binary), "."],
            cwd=ROOT, env=env, check=True,
        )
        # Never collect local configuration or credentials from the working tree.
        files = [binary, ROOT / "README.md", ROOT / "LICENSE", ROOT / "CONTRIBUTING.md",
                 ROOT / "docs/operations.md", ROOT / "docs/preview.png"]
        files.extend(ROOT / "deploy" / name for name in DEPLOY_FILES)
        with target.open("wb") as out, gzip.GzipFile(fileobj=out, mode="wb", mtime=0) as gz:
            with tarfile.open(fileobj=gz, mode="w") as archive:
                for file in files:
                    data = file.read_bytes()
                    if file != binary and file.suffix != ".png":
                        data = data.replace(b"\r\n", b"\n")
                    relative = file.name if file == binary else file.relative_to(ROOT).as_posix()
                    entry = tarfile.TarInfo(name + "/" + relative)
                    entry.size = len(data)
                    entry.mode = 0o755 if file == binary else 0o644
                    archive.addfile(entry, io.BytesIO(data))
    checksum = hashlib.sha256(target.read_bytes()).hexdigest()
    print(target, checksum)
    return f"{checksum}  {target.name}\n"


if __name__ == "__main__":
    DIST.mkdir(exist_ok=True)
    sums = "".join(build(arch) for arch in ["amd64", "arm64"])
    sums += build_installer(DIST / "orbitops-install.run", port=17650)
    (DIST / "SHA256SUMS").write_bytes(sums.encode("ascii"))
