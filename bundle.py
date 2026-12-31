"""Create a single offline Linux installer from the two existing release archives."""
import gzip
import hashlib
import io
from pathlib import Path
import tarfile

ROOT = Path(__file__).resolve().parent


def build_installer(target, *, port, profile="local", profile_port=None,
                    default="仅监听本机", hint=""):
    def render(name, **values):
        text = (ROOT / "packaging" / name).read_text(encoding="utf-8")
        for key, value in values.items():
            text = text.replace("@" + key + "@", str(value))
        return (text.rstrip() + "\n").encode("utf-8")

    def add(name, data, mode=0o644):
        info = tarfile.TarInfo(name)
        info.size, info.mode = len(data), mode
        archive.addfile(info, io.BytesIO(data))

    buffer = io.BytesIO()
    with gzip.GzipFile(fileobj=buffer, mode="wb", mtime=0) as gz:
        with tarfile.open(fileobj=gz, mode="w") as archive:
            add("apply.sh", render("apply.sh", PORT=port, PROFILE=profile,
                                   PROFILE_PORT=profile_port or port, PROFILE_HINT=hint))
            add("LICENSE", (ROOT / "LICENSE").read_bytes())
            add("LICENSE-mvdan-sh.txt", (ROOT / "deploy/LICENSE-mvdan-sh.txt").read_bytes())
            for arch in ("amd64", "arm64"):
                name = "orbitops-linux-" + arch
                with tarfile.open(target.parent / (name + ".tar.gz")) as package:
                    binary = package.extractfile(name + "/orbitops").read()
                add("orbitops-" + arch, binary, 0o755)
    payload = buffer.getvalue()
    header = render("installer.sh", FILE=target.name, DEFAULT=default,
                    DIGEST=hashlib.sha256(payload).hexdigest())
    start = header.count(b"\n") + 1
    target.write_bytes(header.replace(b"@START@", str(start).encode("ascii")) + payload)
    target.chmod(0o755)
    checksum = hashlib.sha256(target.read_bytes()).hexdigest()
    print(target, checksum)
    line = f"{checksum}  {target.name}\n"
    target.with_suffix(".run.sha256").write_bytes(line.encode("ascii"))
    return line
