# 部署与使用指南

## 运行账户与登录

OrbitOps 管理运行它的那台 Linux 主机。一个实例面向一位可信管理员，所有指令都使用服务进程的系统权限。普通命令可能立即执行，审计与二次确认不能代替系统权限控制。请勿向不可信用户共享浏览器会话或登录令牌。

首次安装服务前，确认服务账户能读取所需状态并执行预期的管理操作。安装器不会自动授予 Docker、systemd 或防火墙管理权限。按需要安装 Docker CLI、systemctl、ss、ufw 或 firewall-cmd。

- 登录令牌由程序首次启动时生成。用服务账户执行 `/usr/local/bin/orbitops -show-token`。若设置了自定义数据目录，需加相同的 `-data` 参数。
- 会话有效期为 12 小时。服务重启会清空会话及未完成的确认，磁盘中的登录令牌保留。
- 轮换令牌时，先停止服务，将数据目录下的 `token` 移入仅管理员可读的备份位置，再启动服务并获取新令牌。

## 监听与反向代理

默认监听本机回环地址。可在首次安装时使用 `sudo ./orbitops install-service -remote` 在所有 IPv4 接口上监听。此选项直接提供 HTTP 服务，不会启用 TLS。请先通过防火墙限制来源，避免在不可信网络上传送登录令牌和文件。

推荐在同机部署 HTTPS 反向代理。执行 `sudo systemctl edit orbitops`，填写与浏览器实际地址一致的来源。以下域名仅作示例，保留自己需要的入口即可。

```ini
[Service]
Environment=ORBITOPS_ADDR=127.0.0.1:17650
Environment=ORBITOPS_PUBLIC_ORIGIN=https://ops.example.org,https://portal.example.org
```

保存后执行 `sudo systemctl restart orbitops`。可用 `sudo systemctl cat orbitops` 检查生效的服务文件及覆盖配置。同一变量请只在一处定义。

1. 将 [Nginx 示例](../deploy/nginx-orbitops.conf) 合并到对应的 HTTPS 站点，保持 `proxy_pass` 末尾的斜杠。
2. 执行 `sudo nginx -t && sudo systemctl reload nginx`。
3. 打开 `https://ops.example.org/orbitops/`。代理应转发该前缀下的静态资源与 `orbitops-api/`，保留 Host、Origin 和 Authorization，避免用 HTML 页面替换接口响应。
4. 未配置来源时禁止 iframe 嵌入。配置后，仅允许同源页面嵌入。请把同一来源下的所有页面视为可信管理环境。

前台运行可用 `-addr`、`-public-origin`、`-tls-cert` 和 `-tls-key`。来源包含协议、主机及非默认端口，不含路径，可以重复传入或用英文逗号分隔。命令行参数优先于对应环境变量。

## 对话、模型和手动命令

内置指令可执行常见单步操作。服务启停、容器变更和防火墙规则变更会先显示执行计划。请在确认时检查目标主机、端口及命令。

模型模式需要一个兼容 Chat Completions 的服务。可使用界面配置，或参考 [model.example.json](../deploy/model.example.json) 编辑数据目录中的 `model.json` 后重启。基础地址如 `http://127.0.0.1:11434/v1`，请按模型服务的实际设置调整。启用后会发送近期对话和任务说明。只有启用结果分析时才会把只读操作的输出发给模型。

要添加自定义任务，可参考 [tasks.example.json](../deploy/tasks.example.json) 创建 `tasks.json`，检查命令参数后重启，输入「执行任务 nginx-check」试用。仅允许可信管理员修改任务文件。

手动命令使用非交互式 Shell，每次从根目录开始。普通命令直接执行。识别到删除、磁盘写入等风险时，需要输入「确认执行」再次确认。风险判断可能漏判。命令原文会写入审计，请勿输入密钥。手动命令及其输出不进入模型对话。

## 上传与存储

服务账户的默认数据目录为 `~/.orbitops`。也可以在首次安装时用 `-data` 指定运行账户拥有的 0700 专用目录。

| 文件或目录 | 用途 |
| --- | --- |
| `token` | 主机登录令牌 |
| `model.json` | 模型设置，可能含明文 API 密钥 |
| `tasks.json` | 管理员定义的可选任务 |
| `audit.jsonl` | 命令、确认状态、耗时和上传路径等记录，请按需要轮转 |
| `uploads/` | 默认的文件保存位置 |

单文件上限为 100 MiB。大于 512 KiB 的文件会先检查目标名称，再分块传输。分块遇到网络中断或 HTTP 502、503、504，页面最多自动重试两次。连续 3 分钟未收到有效数据时清理临时文件。上传完成后可复制完整路径。文件不会自动执行，重名时可换子目录重新上传。

要调整上传根目录，可通过 `sudo systemctl edit orbitops` 在 `[Service]` 下设置 `Environment=ORBITOPS_UPLOAD_DIR=/srv/orbitops/uploads`，然后重启服务。选择服务账户可写、支持硬链接且不提供网页访问的专用目录。模拟模式固定使用模拟数据目录。

## 常见问题

| 现象 | 排查方法 |
| --- | --- |
| 登录接口返回 HTML | 检查入口结尾的斜杠、代理路径、重定向和错误页配置 |
| HTTP 403 | 对比浏览器来源与 `ORBITOPS_PUBLIC_ORIGIN`，核对协议、主机和端口 |
| HTTP 409 | 如在上传时发生，请核对是否存在同名文件 |
| 上传返回 HTTP 502 | 先查目标目录和操作记录，再检查代理日志、上游连通性及请求大小限制 |
| 服务启动失败 | 执行 `sudo journalctl -u orbitops -n 80 --no-pager`，检查目录属主、权限及监听地址 |
