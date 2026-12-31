"""Real Nginx + Chromium regression test. All listeners use loopback and temporary data."""
import json
import os
from pathlib import Path
import re
import socket
import subprocess
import sys
import tempfile
import time
import urllib.request

from playwright.sync_api import sync_playwright


def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def exercise(page, origin, token):
    page.set_default_timeout(6000)
    errors, logins = [], []
    page.on("pageerror", lambda err: errors.append(str(err)))
    page.on("request", lambda req: logins.append(req.url) if req.url.endswith("/login") else None)
    for path in ["/", "/orbitops/"]:
        page.goto(origin + path)
        assert page.locator("#settingsToggle").is_visible()
        assert page.evaluate("""() => Array.from(document.styleSheets).some(
            s => s.href === new URL('./style.css', location.href).href && s.cssRules.length > 0
        )""")
        page.locator("#host").click()
        page.locator("#diagnose").click()
        page.locator("#failure.success").wait_for()
        assert path + "orbitops-api/" in page.locator("#failure").inner_text()
        page.locator("#token").fill("0" * 64)
        page.locator("#login .primary").click()
        page.get_by_text("登录令牌不正确", exact=True).wait_for()
        login_url = origin + path + "orbitops-api/login"
        assert logins[-1] == login_url
        page.locator("#token").fill(token)
        if path != "/":
            for status in (200, 403, 502):
                page.route(login_url, lambda route: route.fulfill(
                    status=status, content_type="text/html",
                    body="<html><h1>proxy-private-message</h1></html>"), times=1)
                page.locator("#login .primary").click()
                page.get_by_text(re.compile(f"HTML .*HTTP {status}")).wait_for()
                msg = page.locator("#failure").text_content()
                assert path + "orbitops-api/login" in msg and "proxy-private" not in msg
                assert token not in msg
            page.route(login_url, lambda route: route.fulfill(
                status=307, headers={"Location": "/unexpected-redirect"}), times=1)
            page.locator("#login .primary").click()
            page.get_by_text(re.compile("被重定向")).wait_for()
            page.route(origin + path + "orbitops-api/state", lambda route: route.fulfill(
                status=504, content_type="text/html", body="<html>timeout</html>"), times=1)
            page.locator("#login .primary").click()
            page.get_by_text(re.compile("主机信息接口 .*HTTP 504")).wait_for()
            assert page.locator("#token").input_value() == ""
            count = len(logins)
            page.get_by_text("重试加载", exact=True).click()
            page.locator("#inspect").wait_for()
            assert len(logins) == count, "Retried login instead of state"
        else:
            page.locator("#login .primary").click()
            page.locator("#inspect").wait_for()
        page.locator(".close").click()
        page.locator(".shortcuts button").first.click()
        page.get_by_text("Docker 容器", exact=True).wait_for()
        page.reload()
        page.locator("pre").last.wait_for()
        page.locator("#settingsToggle").click()
        page.locator("#settingsMenu #logout").click()
        page.locator("#leave").click()
        page.locator("#modal").wait_for(state="hidden")
        page.locator("#conversation").wait_for(state="hidden")
        print("OK: browser login, state, chat, reload and logout at", path)
    assert not errors, errors


def main():
    binary, nginx = (Path(arg).resolve() for arg in sys.argv[1:3])
    snippet = (Path(__file__).resolve().parents[1] / "deploy/nginx-orbitops.conf").read_text()
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        (root / "logs").mkdir()
        (root / "temp").mkdir()
        external = port()
        origin = f"http://127.0.0.1:{external}"
        run = [binary, "-data", root / "data", "-addr", "127.0.0.1:0",
               "-public-origin", origin, "-demo"]
        with subprocess.Popen(run, stderr=subprocess.PIPE) as server:
            try:
                upstream = re.search(rb"127\.0\.0\.1:\d+", server.stderr.readline())[0].decode()
                snippet = snippet.replace("127.0.0.1:17650", upstream)
                config = f"""
daemon off;
master_process off;
events {{ worker_connections 64; }}
http {{
    access_log off;
    server {{
        listen 127.0.0.1:{external};
        server_name localhost;
        location /api/ {{ return 502; }}
        location / {{ proxy_pass http://{upstream}; }}
        {snippet}
    }}
}}
"""
                (root / "nginx.conf").write_text(config, encoding="utf-8")
                cmd = [nginx, "-p", root.as_posix() + "/", "-c", "nginx.conf"]
                subprocess.run([*cmd, "-t"], check=True, cwd=root)
                with subprocess.Popen(cmd, cwd=root) as proxy:
                    try:
                        opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
                        for _ in range(60):
                            if proxy.poll() is not None:
                                raise RuntimeError("Nginx exited")
                            try:
                                with opener.open(origin + "/orbitops/orbitops-api/health", timeout=1) as r:
                                    assert json.load(r) == {"service":"OrbitOps","status":"ok"}
                                break
                            except urllib.error.HTTPError:
                                raise
                            except urllib.error.URLError:
                                time.sleep(.05)
                        else:
                            raise RuntimeError("Nginx did not start")
                        token = (root / "data/demo/token").read_text().strip()
                        with sync_playwright() as pw:
                            browser = pw.chromium.launch(channel=os.getenv("BROWSER_CHANNEL"))
                            try:
                                exercise(browser.new_page(), origin, token)
                            finally:
                                browser.close()
                    finally:
                        proxy.terminate()
            finally:
                server.terminate()


if __name__ == "__main__":
    main()
