package main

import (
	"bytes"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed deploy/orbitops.service deploy/remote.conf
var serviceFiles embed.FS

const (
	serviceBinary = "/usr/local/bin/orbitops"
	serviceUnit   = "/etc/systemd/system/orbitops.service"
)

func installService(args []string) error {
	flags := flag.NewFlagSet("install-service", flag.ContinueOnError)
	remote := flags.Bool("remote", false, "允许远程访问，监听 0.0.0.0:17650。首次安装默认仅允许本机访问")
	account := flags.String("user", "", "首次安装的服务账户，默认是调用 sudo 的用户")
	data := flags.String("data", "", "首次安装的数据目录，默认是服务账户的 ~/.orbitops")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("用法：sudo ./orbitops install-service [-remote] [-user 账户] [-data 绝对路径]")
	}
	if runtime.GOOS != "linux" {
		return errors.New("请在使用 systemd 的 Linux 主机上安装服务")
	}
	if os.Geteuid() != 0 {
		return errors.New("安装系统服务需要管理员权限，请用 sudo 执行安装命令")
	}
	ctl := binary("systemctl")
	if _, err := os.Stat("/run/systemd/system"); err != nil || ctl == "" {
		return errors.New("当前系统未运行 systemd 或找不到 systemctl")
	}

	// Keep a running installation's unit (including User and -data) intact.
	_, err := os.Lstat(serviceUnit)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	fresh := os.IsNotExist(err)
	var unit []byte
	if fresh || *account != "" || *data != "" {
		if *account == "" {
			*account = os.Getenv("SUDO_USER")
		}
		if *account == "" {
			*account = "root"
		}
		u, err := user.Lookup(*account)
		if err != nil {
			return fmt.Errorf("找不到服务账户 %q，请用 -user 指定本机账户", *account)
		}
		if *data == "" {
			*data = path.Join(u.HomeDir, ".orbitops")
		}
		unit, err = renderServiceUnit(u.Username, *data)
		if err != nil {
			return err
		}
	}
	// Copy the image actually being executed, even if the unpack directory
	// changes during installation. No service files are read from that directory.
	if err := installServiceFiles("/", "/proc/self/exe", unit, *remote); err != nil {
		return err
	}
	cmd := exec.Command(ctl, "daemon-reload")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("文件已安装，systemctl daemon-reload 失败：%w", err)
	}
	if fresh {
		fmt.Printf("已安装 orbitops.service，运行账户 %s，数据目录 %s\n", *account, *data)
		fmt.Println("启动并设为开机自启：sudo systemctl enable --now orbitops")
		fmt.Println("仅本次启动：sudo systemctl start orbitops")
	} else {
		fmt.Println("已更新 OrbitOps，保留原服务账户和数据目录。请执行 sudo systemctl restart orbitops")
	}
	fmt.Println("查看状态：sudo systemctl status orbitops --no-pager")
	return nil
}

func renderServiceUnit(account, data string) ([]byte, error) {
	if !safeName.MatchString(account) && !(strings.HasPrefix(account, "_") && safeName.MatchString("u"+account)) {
		return nil, errors.New("无效的服务账户名")
	}
	if !path.IsAbs(data) || path.Clean(data) == "/" || strings.ContainsAny(data, "\\\"%$\r\n\t\x00") {
		return nil, errors.New("-data 需要绝对目录路径，不能包含引号、反斜杠、控制符、% 或 $")
	}
	template, err := serviceFiles.ReadFile("deploy/orbitops.service")
	if err != nil {
		return nil, err
	}
	text := strings.ReplaceAll(string(template), "\r\n", "\n")
	text = strings.Replace(text, "User=root\n", "User="+account+"\n", 1)
	text = strings.Replace(text, "-data /var/lib/orbitops\n", "-data \""+data+"\"\n", 1)
	return []byte(text), nil
}

func installServiceFiles(root, image string, unit []byte, remote bool) error {
	unitPath := filepath.Join(root, serviceUnit)
	executable := filepath.Join(root, serviceBinary)
	// Validate all existing configuration before replacing the executable.
	current, err := os.ReadFile(unitPath)
	if err == nil {
		if !bytes.Contains(current, []byte("ExecStart="+serviceBinary+" ")) && !bytes.Contains(current, []byte("ExecStart="+serviceBinary+"\n")) {
			return fmt.Errorf("已有自定义服务 %s，请核对 ExecStart 并手动升级", unitPath)
		}
		if unit != nil && !bytes.Equal(unit, current) {
			return errors.New("已存在不同的服务配置。升级请省略 -user 和 -data，更改账户或目录请编辑现有服务")
		}
		unit = nil
	} else if !os.IsNotExist(err) || unit == nil {
		return err
	}

	var config []byte
	var configPath string
	if remote {
		configPath = filepath.Join(unitPath+".d", "remote.conf")
		config, err = serviceFiles.ReadFile("deploy/remote.conf")
		if err != nil {
			return err
		}
		config = bytes.ReplaceAll(config, []byte("\r\n"), []byte("\n"))
		if old, err := os.ReadFile(configPath); err == nil {
			existing := strings.TrimSpace(strings.ReplaceAll(string(old), "\r\n", "\n"))
			if existing != strings.TrimSpace(string(config)) {
				return fmt.Errorf("保留现有自定义配置 %s，请省略 -remote 升级程序，或手动调整监听地址", configPath)
			}
			config = nil
		} else if !os.IsNotExist(err) {
			return err
		}
	}

	f, err := os.Open(image)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := installFile(executable, f, 0755); err != nil {
		return err
	}
	if unit != nil {
		if err := installFile(unitPath, bytes.NewReader(unit), 0644); err != nil {
			return err
		}
	}
	if config != nil {
		if err := installFile(configPath, bytes.NewReader(config), 0644); err != nil {
			return err
		}
	}
	return nil
}

// Rename on the destination filesystem so an active service can finish
// using its old executable until the administrator restarts it.
func installFile(dest string, src io.Reader, mode os.FileMode) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".orbitops-install-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, src)
	if err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), dest)
}
