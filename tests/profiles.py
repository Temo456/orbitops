"""Check release isolation without touching a developer's actual local profiles."""
import io
from pathlib import Path
import sys
import tarfile
import tempfile
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import build


def main():
    origin = "https://isolated-build.example.org"
    with tempfile.TemporaryDirectory() as work, patch.object(build, "ROOT", Path(work)):
        folder = Path(work) / ".local" / "office"
        folder.mkdir(parents=True)
        conf = folder / "office.conf"
        conf.write_text("[Service]\nEnvironment=ORBITOPS_ADDR=0.0.0.0:17770\n"
                        f"Environment=ORBITOPS_PUBLIC_ORIGIN={origin}\n", encoding="utf-8")
        site = build.load_profile("office")
        assert origin in site.flags() and site.proxy_port == 17770
        assert build.load_profile("public").flags() == "-s -w"
        for name in ("local", "remote", "../office", "office/test", "name with spaces"):
            try:
                build.load_profile(name)
            except ValueError:
                continue
            raise AssertionError(name)
        conf.write_text(conf.read_text(encoding="utf-8") + "Environment=EXTRA=1\n", encoding="utf-8")
        try:
            build.load_profile("office")
        except ValueError:
            pass
        else:
            raise AssertionError("unexpected service directives accepted")

    # Check that the actual linker target is still valid after package renames.
    marker = origin.encode()
    assert marker in build.compile_linux("amd64", site)
    public = build.ROOT / "dist" / "public"
    for arch in ("amd64", "arm64"):
        with tarfile.open(public / f"orbitops-linux-{arch}.tar.gz") as package:
            for entry in package:
                assert marker not in package.extractfile(entry).read()
                assert not entry.name.endswith("office.conf")
    header, payload = (public / "orbitops-install.run").read_bytes().split(b"\nexit 0\n", 1)
    assert marker not in header
    with tarfile.open(fileobj=io.BytesIO(payload)) as package:
        for entry in package:
            assert marker not in package.extractfile(entry).read()


if __name__ == "__main__":
    main()
