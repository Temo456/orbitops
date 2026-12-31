"""Run with python -B tests/upload_proxy.py path-to-binary (Playwright Chromium)."""

import os
import re
import subprocess
import sys
from contextlib import closing
from http.client import HTTPConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from tempfile import TemporaryDirectory
from threading import Thread

from playwright.sync_api import sync_playwright


class Gateway(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def forward(self):
        proxy = self.server
        size = int(self.headers.get("Content-Length", 0))
        if size > 1024 * 1024:
            self.send_error(413)
            return

        headers = {k: self.headers[k] for k in ("Content-Type", "Origin", "Authorization")
                   if k in self.headers}
        with closing(HTTPConnection("127.0.0.1", proxy.backend_port, timeout=30)) as upstream:
            upstream.request(self.command, self.path, self.rfile.read(size) if size else None, headers)
            response = upstream.getresponse()
            body = response.read()

        if self.headers.get_content_type() == "application/octet-stream" and response.status == 200:
            proxy.chunks.append(self.path)
            # The backend has already accepted the bytes. Lose just the second ACK.
            if len(proxy.chunks) == 2:
                self.send_error(502)
                return
        if response.status == 409:
            proxy.conflict = True
        self.send_response(response.status)
        self.send_header("Content-Type", response.getheader("Content-Type", "application/octet-stream"))
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    do_GET = do_POST = forward


def upload(page, source):
    page.locator("#settingsToggle").click()
    page.locator("#settingsMenu [data-open=upload]").click()
    page.locator("#uploadFiles").set_input_files(source)
    page.locator("#uploadStart").click()
    page.locator("#uploadStatus").wait_for(timeout=90_000)
    message = page.locator(".transfer").inner_text()
    page.locator("#uploadCancel").click()
    return message


def exercise(page, origin, root, proxy):
    page.goto(origin)
    page.locator("#host").click()
    page.locator("#token").fill((root / "demo/token").read_text().strip())
    page.locator("#login .primary").click()
    page.locator("#inspect").wait_for()
    page.locator(".close").click()

    source = root / "sample.bin"
    target = root / "demo/uploads" / source.name
    original = os.urandom(27 * 512 * 1024)  # 13.5 MiB
    source.write_bytes(original)
    result = upload(page, source)
    assert "上传成功" in result, result
    assert len(proxy.chunks) > 2 and proxy.chunks[1] in proxy.chunks[2:], "Missing chunk retry"
    assert target.read_bytes() == original, "Corrupted upload after retry"

    sent = len(proxy.chunks)
    source.write_bytes(bytes(len(original)))
    result = upload(page, source)
    assert "同名文件已存在" in result and proxy.conflict, result
    assert len(proxy.chunks) == sent, "Duplicate should be rejected before sending data"
    assert target.read_bytes() == original, "Duplicate overwrote the existing file"


def main(binary):
    with TemporaryDirectory() as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Gateway) as proxy:
        origin = f"http://127.0.0.1:{proxy.server_port}"
        proxy.chunks = []
        proxy.conflict = False
        command = [binary, "-demo", "-addr", "127.0.0.1:0", "-data", tmp, "-public-origin", origin]
        with subprocess.Popen(command, stderr=subprocess.PIPE) as proc:
            try:
                listener = re.search(rb"127\.0\.0\.1:(\d+)", proc.stderr.readline())
                assert listener, "Failed to start demo server"
                proxy.backend_port = int(listener[1])
                thread = Thread(target=proxy.serve_forever, daemon=True)
                thread.start()
                try:
                    with sync_playwright() as playwright:
                        browser = playwright.chromium.launch(channel=os.getenv("BROWSER_CHANNEL"))
                        exercise(browser.new_page(), origin, Path(tmp), proxy)
                        browser.close()
                finally:
                    proxy.shutdown()
                    thread.join()
            finally:
                proc.terminate()
    print("OK: 13.5 MiB upload, 1 MiB proxy limit, lost ACK retry, duplicate rejection")


if __name__ == "__main__":
    main(Path(sys.argv[1]).resolve())
