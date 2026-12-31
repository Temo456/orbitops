# OrbitOps

**用中文对话管理一台 Linux 主机。** 检查 Docker、查看端口、启停服务和上传文件，都可以在浏览器里完成。全套网页和后端打包成一个 Go 程序。内置指令可以独立工作，也可以连接自己的大模型。

Self-hosted Linux operations console with a Chinese chat interface, optional local LLM support, command review and audit logs.

![OrbitOps 单栏终端和快捷操作](docs/preview.png)

[查看浅色模式](docs/preview-light.png)

## 一键安装到 Linux

从 [GitHub Actions](https://github.com/Temo456/orbitops/actions/workflows/ci.yml) 选择主分支最近一次成功的构建，下载并解压 `orbitops-linux-installer`。将其中的 `orbitops-install.run` 复制到使用 systemd 的 Linux 主机，在文件所在目录执行一条命令。

```sh
sudo sh ./orbitops-install.run
```

安装包离线运行，自动识别 x86_64 和 ARM64。首次安装会启动服务并设置开机自启，默认只监听 [本机地址](http://127.0.0.1:17650/)。按终端提示在主机查看登录令牌。登录后可以使用服务账户的权限执行命令，请只向可信管理员开放。

升级时再次运行同一条命令即可。已运行相同版本时跳过重启。不同版本会先备份，再替换程序并启动服务，保留原有配置和数据。更多选项见[安装与升级说明](docs/operations.md#离线安装与升级)。

## 先在模拟环境试用

安装 Go 1.25 或更新版本后，克隆项目并启动演示。

```bash
git clone https://github.com/Temo456/orbitops.git
cd orbitops
go build -trimpath -o orbitops .
./orbitops -demo
```

在另一个终端进入同一目录，用相同账户查看模拟环境的登录令牌。

```bash
./orbitops -demo -show-token
```

打开 [本机控制台](http://127.0.0.1:17650/)，用令牌登录，试试「查看 Docker 运行状态」。模拟模式使用示例数据，跳过真实主机命令。上传文件和模型配置仍会写入 `~/.orbitops/demo/`，连接模型时会向配置的地址发送请求。

## 终端快捷操作

右上角「设置」集中管理主机、最近对话、文件、操作记录和模型。输入框为空时，↑ ↓ 可以找回当前对话的输入。手动命令模式仅回看手动命令。

默认使用深色界面。在「设置」里打开「浅色模式」即可切换，登录前也能用。浏览器会为当前访问入口记住选择。

在「对话」模式输入 `/` 打开快捷命令，用 ↑ ↓ 选择，Tab 补全，Enter 执行，Esc 收起。Shift + Enter 换行，Ctrl + K 新建对话。输入 `/history` 搜索对话，`/audit` 查看操作记录，`/help` 查看帮助。

| 想做什么 | 可以这样操作 |
| --- | --- |
| 检查资源 | 输入「查看磁盘使用情况」或点击「系统体检」 |
| 查看容器 | 输入「查看 Docker 运行状态」或 `/docker` |
| 管理服务 | 输入「重启 nginx」，核对待执行操作后确认 |
| 定位端口 | 输入「检查 8080 端口占用」 |
| 上传文件 | 输入 `/upload`、点击回形针或拖入文件，上传后复制完整路径 |
| 手动运行命令 | 切换到「命令」模式，或输入 `/cmd df -h` |

## 部署到 Linux

> **权限范围**　登录者可以用服务账户的权限执行 Shell 命令。请仅向可信管理员开放控制台，用具备所需权限的账户运行服务。对外访问请配置 HTTPS 并限制访问范围。风险识别可能漏判，执行前请核对命令。

在使用 systemd 的 Linux 上，退出模拟程序后安装已编译的二进制。程序运行时无需 Go、Python 或 Node.js。

```bash
sudo ./orbitops install-service
sudo systemctl enable --now orbitops
sudo systemctl status orbitops --no-pager
/usr/local/bin/orbitops -show-token
```

首次安装默认使用调用 sudo 的用户及其 `~/.orbitops` 目录。直接用 root 安装会以 root 运行。可用 `-user` 和 `-data` 指定运行账户和专用绝对目录，目录权限应为 0700。查看令牌时使用相同账户和数据目录。模拟令牌与真实主机令牌分开保存。

默认监听 `127.0.0.1:17650`。远程访问可以从自己的电脑建立 SSH 端口转发，再打开本机控制台。

```bash
ssh -N -L 17650:127.0.0.1:17650 user@server.example.org
```

如需直接监听其他地址、配置多个入口或使用 Nginx 子路径，请参考[部署与使用指南](docs/operations.md)。

升级时，在新版本的解压目录执行以下命令。安装程序保留原有服务账户和数据目录。重启后需要重新登录。

```bash
sudo ./orbitops install-service
sudo systemctl restart orbitops
```

## 可选的大模型

在右上角「设置」中打开「模型配置」，或输入 `/model`。填写兼容 Chat Completions 的 API 基础地址、模型名称和可选密钥，测试连接后保存。模型可选择内置操作及管理员预先配置的任务。手动 Shell 命令通过单独的通道执行。

开启模型后，最近的对话文字和自定义任务说明会发给模型。开启结果分析还会发送只读命令输出，其中可能包含日志和敏感信息。上传操作本身不会将文件内容发送给模型。

## 开发和打包

```bash
go test ./...
go vet ./...
python3 build.py
cd dist/public && sha256sum -c SHA256SUMS
```

`build.py` 需要 Python 3.9 或更高版本。默认生成 `dist/public/orbitops-install.run`、两种架构的压缩包和校验清单。使用自有代理配置时，在同一个项目中[指定部署配置](CONTRIBUTING.md#构建指定部署配置)，各配置的产物分目录保存。

## 许可证

OrbitOps 使用 [MIT 许可证](LICENSE)。Shell 语法解析使用 [mvdan.cc/sh/v3](https://github.com/mvdan/sh)，其[许可证](deploy/LICENSE-mvdan-sh.txt)随发布包提供。
