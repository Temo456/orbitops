# 参与开发

请在 Issue 中写明系统、架构、复现步骤、预期行为和实际结果。请使用模拟数据，提交前移除令牌、模型密钥、日志中的个人信息和实际部署地址。

## 目录

| 路径 | 内容 |
| --- | --- |
| `main.go`、`internal/orbitops/` | 入口、后端逻辑和 Go 测试 |
| `web/` | 浏览器界面和嵌入文件清单 |
| `deploy/` | 服务模板、代理示例和许可证 |
| `build.py`、`packaging/` | 统一构建入口和离线安装流程 |
| `tests/`、`docs/` | 集成测试、文档和预览图 |
| `.local/`、`dist/` | 本地部署配置和构建产物，Git 忽略这两个目录 |

## 构建指定部署配置

`python3 build.py` 只生成通用包，输出到 `dist/public/`。如需预设代理入口，可在本地新建 `.local/office/office.conf`，内容如下。

```ini
[Service]
Environment=ORBITOPS_ADDR=0.0.0.0:17651
Environment=ORBITOPS_PUBLIC_ORIGIN=https://ops.example.org,https://portal.example.org
```

执行 `python3 build.py --profile office`，得到 `dist/office/orbitops-office.run` 和手动安装包。首次安装默认启用此配置。手动安装对应的参数为 `install-service -office`。可选的同目录 `remote.conf` 沿用 `deploy/remote.conf` 格式，控制本机及远程直连端口。同目录的 `README.md` 可覆盖专用压缩包内的说明。

这些部署参数会编进指定版本的程序。请只填写监听端口和浏览器来源，不要填写令牌或密钥。只对外分发 `dist/public/` 中的产物。构建配置互相独立，切换时无需复制或修改源码。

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
- 网页资源由 `web/embed.go` 显式嵌入。新增资源时更新相应的文件清单。
- 发布包的部署模板清单位于 `build.py`。只添加通用示例。运行时配置、私钥、令牌和上传目录请保存在仓库之外。
- 提交 Pull Request 时说明变更目的、影响范围和测试结果。界面截图请使用模拟模式。
