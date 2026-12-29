# 参与开发

请在 Issue 中写明系统、架构、复现步骤、预期行为和实际结果。请使用模拟数据，提交前移除令牌、模型密钥、日志中的个人信息和实际部署地址。

## 本地检查

开发需要 Go 1.25 或更新版本。首次构建会下载 Go 模块。以下检查在 Linux 上还会测试实际程序启动、登录及只读系统查询。

```bash
go build -trimpath -o orbitops .
ORBITOPS_TEST_BINARY="$PWD/orbitops" go test -count=1 ./...
go vet ./...
```

## 浏览器回归测试

在独立的 Python 环境中安装 Playwright 和 Chromium。测试程序使用临时数据目录和本机回环监听。已有 Chrome 时可以设置 `BROWSER_CHANNEL=chrome`。

```bash
python3 -m pip install playwright
python3 -m playwright install chromium
python3 tests/smoke.py ./orbitops /tmp/orbitops-screens
python3 tests/upload_proxy.py ./orbitops
```

若已安装 Nginx，可另行执行 `python3 tests/proxy.py ./orbitops "$(command -v nginx)"` 测试根路径和子路径代理。

## 提交变更

- 为行为变化补充测试。提交 Go 代码前运行 `gofmt`。
- 网页资源由 `main.go` 显式嵌入。新增资源时更新相应的文件清单。
- 发布包的部署模板清单位于 `build.py`。只添加通用示例。运行时配置、私钥、令牌和上传目录请保存在仓库之外。
- 提交 Pull Request 时说明变更目的、影响范围和测试结果。界面截图请使用模拟模式。
