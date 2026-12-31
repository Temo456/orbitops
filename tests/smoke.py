"""Optional browser smoke test. Run with a local executable and Playwright."""
import os
import json
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from threading import Thread
import socket
import subprocess
import sys
import tempfile
import time
from pathlib import Path
from playwright.sync_api import sync_playwright


class FakeModel(BaseHTTPRequestHandler):
    requests = []

    def do_POST(self):
        assert self.path == "/v1/chat/completions"
        assert self.headers["Authorization"] == "Bearer demo-only"
        payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        self.requests.append(payload)
        assert payload["model"] == "local-test"
        text = '{"actions":[{"op":"docker.list"}]}'
        if "不可信数据" in payload["messages"][0]["content"]:
            text = "模拟查询分析完成"
        body = json.dumps({"choices":[{"message":{"role":"assistant","content":text}}]}).encode()
        self.send_response(200)
        self.send_header("Content-Type","application/json")
        self.end_headers()
        self.wfile.write(body)


def open_settings_menu(page):
    page.locator("#settingsToggle").click()
    menu = page.locator("#settingsMenu")
    menu.wait_for()
    fits_viewport(menu)
    # Playwright can scroll off-screen buttons into view before clicking.
    assert menu.evaluate("""el => {
        const items = [...el.querySelectorAll('button:not([hidden])')];
        return el.scrollWidth <= el.clientWidth && items.every((item, i) =>
            item.scrollWidth <= item.clientWidth &&
            (!i || item.offsetTop >= items[i-1].offsetTop + items[i-1].offsetHeight));
    }"""), "Settings must form one column without horizontal scrolling"
    return menu


def open_setting(page, selector):
    menu = open_settings_menu(page)
    menu.locator(selector).click()
    menu.wait_for(state="hidden")


def fits_viewport(locator):
    assert locator.evaluate("""el => {
        const box = el.getBoundingClientRect();
        return box.left >= 0 && box.right <= innerWidth &&
               box.top >= 0 && box.bottom <= innerHeight;
    }""")


def check_theme(page, shots):
    def scheme():
        return page.evaluate("getComputedStyle(document.documentElement).colorScheme")

    assert scheme() == "dark"
    menu = open_settings_menu(page)
    switch = menu.locator('#themeToggle[role="switch"]')
    assert switch.get_attribute("aria-checked") == "false"
    switch.click()
    assert menu.is_visible() and scheme() == "light"
    page.keyboard.press("Escape")
    menu.wait_for(state="hidden")
    page.reload()
    assert scheme() == "light"
    page.screenshot(path=shots / "light.png")
    open_settings_menu(page)
    assert switch.get_attribute("aria-checked") == "true"
    switch.press("Space")
    assert scheme() == "dark" and switch.get_attribute("aria-checked") == "false"
    page.locator("#prompt").click()
    menu.wait_for(state="hidden")


def check(page, url, token, shots, model):
    page.set_default_timeout(5000)
    errors = []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.set_viewport_size({"width": 1440, "height": 900})
    if os.getenv("ORBITOPS_TEST_LAN"):
        # Present an ordinary HTTP LAN origin to Chromium without opening a LAN port.
        origin = "http://orbitops.test:17650"

        def forward(route):
            headers = dict(route.request.headers)
            headers.pop("host", None)
            if headers.get("origin") == origin:
                headers["origin"] = url
            response = route.fetch(url=url + route.request.url[len(origin):], headers=headers)
            route.fulfill(response=response)

        page.route(origin + "/**", forward)
        page.goto(origin)
        assert not page.evaluate("window.isSecureContext")
    else:
        page.goto(url)
    check_theme(page, shots)
    page.locator("#host").click()
    page.locator("#token").fill(token)
    page.locator("#login .primary").click()
    page.locator("#inspect").wait_for()
    page.locator(".close").click()
    assert not page.locator("#sidebar").count()
    assert not page.locator("#settingsMenu").is_visible()
    page.screenshot(path=shots / "desktop.png")
    open_setting(page, "[data-open=host]")
    page.locator("#inspect").wait_for()
    page.locator(".close").click()
    prompt = page.locator("#prompt")
    suggestions = page.locator("#suggestions")
    prompt.fill("/")
    suggestions.wait_for()
    prompt.press("ArrowDown")
    prompt.press("ArrowUp")
    page.screenshot(path=shots / "commands.png")
    for width, height in [(320, 568), (812, 375)]:
        page.set_viewport_size({"width": width, "height": height})
        fits_viewport(suggestions)
        fits_viewport(page.locator("#send"))
        fits_viewport(page.locator("#settingsToggle"))
        assert page.locator("#settingsToggle").evaluate("el=>el.scrollHeight<=el.clientHeight")
    page.set_viewport_size({"width": 1440, "height": 900})
    prompt.press("Escape")
    suggestions.wait_for(state="hidden")
    prompt.fill("/dock")
    prompt.press("Tab")
    assert prompt.input_value().strip() == "/docker"
    prompt.fill("/help")
    prompt.press("Enter")
    page.locator("#modal").wait_for()
    assert "使用帮助" in page.locator("#modal").inner_text()
    page.locator(".close").click()
    assert not prompt.input_value()
    open_setting(page, "[data-open=upload]")
    sample = {"name": "巡检报告.txt", "mimeType": "text/plain", "buffer": b"upload-private-42"}
    page.locator("#uploadFiles").set_input_files([sample, {"name": "data.bin", "mimeType": "application/octet-stream", "buffer": bytes(range(256)) * 512}])
    page.locator("#uploadDir").fill("reports/daily")
    page.screenshot(path=shots / "upload.png")
    page.locator("#uploadStart").click()
    page.locator("#uploadStatus.success").wait_for()
    assert page.locator("[data-path]").count() == 2
    page.locator("#uploadCancel").click()
    page.set_viewport_size({"width": 390, "height": 844})
    page.screenshot(path=shots / "mobile.png")
    assert not page.evaluate('document.body.scrollWidth>innerWidth')
    fits_viewport(prompt)
    fits_viewport(page.locator("#send"))
    menu = open_settings_menu(page)
    for view in ("host", "settings", "history", "upload", "audit", "help"):
        assert menu.locator(f"[data-open={view}]").is_visible()
    page.screenshot(path=shots / "mobile-settings.png")
    page.keyboard.press("Escape")
    menu.wait_for(state="hidden")
    page.locator("#composer").evaluate("""element=>{
        const data=new DataTransfer();
        data.items.add(new File(['second'], '巡检报告.txt'));
        element.dispatchEvent(new DragEvent('drop', {dataTransfer:data,bubbles:true,cancelable:true}));
    }""")
    page.locator("#uploadDir").fill("reports/daily")
    page.locator("#uploadStart").click()
    page.get_by_text("同名文件已存在", exact=False).wait_for()
    page.locator("#uploadDir").fill("reports/retry")
    page.locator("#uploadStart").click()
    page.locator("#uploadStatus.success").wait_for()
    assert "retry" in page.locator(".fileInfo code").inner_text()
    assert not page.locator("#modal").evaluate("el=>el.scrollWidth>el.clientWidth")
    page.screenshot(path=shots / "mobileupload.png")
    page.locator(".close").click()
    page.locator(".shortcuts button").first.click()
    page.get_by_text("Docker 容器", exact=True).wait_for()
    assert "postgres" in page.locator("pre").last.inner_text()
    page.screenshot(path=shots / "mobilechat.png")
    assert not page.evaluate('document.body.scrollWidth>innerWidth')
    prompt.press("ArrowUp")
    assert "docker" in prompt.input_value().lower()
    prompt.press("ArrowDown")
    assert prompt.input_value() == ""
    prompt.press("Control+k")
    page.locator("#conversation").wait_for(state="hidden")
    open_setting(page, "[data-open=history]")
    page.locator("#filter").fill("no-such-thread")
    assert not page.locator("#recent [data-thread]:visible").count()
    page.locator("#filter").fill("docker")
    page.locator("#recent [data-thread]").first.click()
    page.locator("#modal").wait_for(state="hidden")
    assert "postgres" in page.locator("pre").last.inner_text()
    page.set_viewport_size({"width": 1280, "height": 800})

    def ask(q):
        page.locator("#prompt").fill(q)
        page.locator("#prompt").press("Enter")
        page.locator("#send:enabled").wait_for()

    ask("重启 nginx")
    page.locator("[data-reject]").click()
    page.get_by_text("已取消，未执行任何命令。", exact=True).wait_for()
    ask("启动容器 worker")
    page.locator("[data-approve]").wait_for()
    page.screenshot(path=shots / "confirm.png")
    page.locator("[data-approve]").click()
    page.get_by_text("变更命令已完成，请核对执行结果。", exact=True).wait_for()
    assert "running" in page.locator("pre").last.inner_text()
    ask("放行 8080/tcp 端口")
    page.locator("[data-approve]").click()
    page.locator("#send:enabled").wait_for()
    assert "8080/tcp" in page.locator("pre").last.inner_text()
    page.screenshot(path=shots / "chat.png")
    open_setting(page, "[data-open=audit]")
    page.locator(".auditRow").first.wait_for()
    assert "ufw allow" in page.locator("#content").inner_text()
    assert "巡检报告.txt" in page.locator("#content").inner_text()
    assert "upload-private-42" not in page.locator("#content").inner_text()
    page.locator(".close").click()
    open_setting(page, "#new")
    ask("/docker")
    assert "postgres" in page.locator("pre").last.inner_text()
    ask("/new")
    page.locator("#conversation").wait_for(state="hidden")
    open_setting(page, "[data-open=settings]")
    page.screenshot(path=shots / "model.png")
    page.locator("#base").fill(f"http://127.0.0.1:{model.server_port}/v1")
    page.locator("#name").fill("local-test")
    page.locator("#key").fill("demo-only")
    page.locator("#analyze").check()
    page.locator("#probe").click()
    page.locator("#failure").get_by_text("连接成功", exact=False).wait_for()
    page.locator("#config .primary").click()
    page.locator("#modal").wait_for(state="hidden")
    before = len(FakeModel.requests)
    ask("/cmd printf 'manual-only-42' | head")
    assert "manual-only-42" in page.locator("pre").last.inner_text()
    assert not page.locator("[data-approve]").count()
    prompt.press("ArrowUp")
    assert prompt.input_value().startswith("/cmd printf")
    prompt.press("ArrowDown")
    page.locator("#commandMode").click()
    assert page.locator("#commandHint").is_visible()
    ask("rm -rf -- /tmp/orbitops-demo-manual-only-42")
    assert page.locator("[data-approve]").is_disabled()
    page.set_viewport_size({"width": 375, "height": 820})
    assert not page.evaluate('document.body.scrollWidth>innerWidth')
    page.screenshot(path=shots / "sensitive.png")
    page.locator("[data-phrase]").fill("确认")
    assert page.locator("[data-approve]").is_disabled()
    page.locator("[data-phrase]").fill("确认执行")
    page.locator("[data-approve]").click()
    page.locator("#send:enabled").wait_for()
    assert "未在主机执行" in page.locator("pre").last.inner_text()
    ask("docker system prune -f")
    page.locator("[data-reject]").click()
    page.locator("#send:enabled").wait_for()
    assert len(FakeModel.requests) == before
    page.locator("#commandMode").click()
    page.set_viewport_size({"width": 1280, "height": 800})
    ask("请用模型查询我的容器")
    page.get_by_text("模拟查询分析完成").wait_for()
    assert len(FakeModel.requests) > before
    assert "manual-only-42" not in json.dumps(FakeModel.requests)
    assert "upload-private-42" not in json.dumps(FakeModel.requests)
    assert "docker system prune" not in json.dumps(FakeModel.requests)
    page.locator("pre").last.wait_for()
    page.reload()
    page.locator("pre").last.wait_for()
    open_setting(page, "#logout")
    page.locator("#leave").click()
    page.locator("#modal").wait_for(state="hidden")
    page.locator("#conversation").wait_for(state="hidden")
    assert not page.evaluate("Object.keys(sessionStorage).some(k => k.startsWith('orbitHistory'))")
    assert not errors, errors
    print("Browser smoke test passed.")


def main():
    binary, shots = [Path(x).resolve() for x in sys.argv[1:]]
    shots.mkdir(exist_ok=True)
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        address = "127.0.0.1:" + str(sock.getsockname()[1])
    with tempfile.TemporaryDirectory() as tmp:
        with subprocess.Popen([binary, "-demo", "-addr", address, "-data", tmp]) as p:
            try:
                token = Path(tmp) / "demo" / "token"
                for _ in range(100):
                    if token.exists() and token.stat().st_size:
                        break
                    time.sleep(0.05)
                with sync_playwright() as playwright:
                    browser = playwright.chromium.launch(channel=os.getenv("BROWSER_CHANNEL"))
                    try:
                        with ThreadingHTTPServer(("127.0.0.1", 0), FakeModel) as model:
                            Thread(target=model.serve_forever, daemon=True).start()
                            try:
                                check(browser.new_page(), "http://" + address, token.read_text().strip(), shots, model)
                            finally:
                                model.shutdown()
                    finally:
                        browser.close()
            finally:
                p.terminate()


if __name__ == "__main__":
    main()
