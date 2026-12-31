package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed web/index.html web/style.css web/theme.js web/icons.js web/app.js web/upload.js web/assistant.svg web/mark.svg
var ui embed.FS

const sessionLife = 12 * time.Hour
const approvalLife = 3 * time.Minute

type server struct {
	dir, token    string
	uploadDir     string
	demo          bool
	remote        bool
	publicOrigins publicOrigins
	tasks         map[string]task
	mu            sync.Mutex
	sessions      map[string]time.Time
	pending       map[string]pending
	config        modelConfig
	auditMu       sync.Mutex
	changing      sync.Mutex
	slots         chan struct{}
	uploads       chan struct{}
	transfers     uploadTable
	run           func(context.Context, command) result
}

func nonce() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func writePrivate(file string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(file), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), file)
}

func strictJSON(data []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("多余的 JSON 数据")
	}
	return nil
}

func newServer(dir string, demo bool) (*server, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || !privateDir(info) {
		return nil, fmt.Errorf("请使用当前用户拥有、权限为 0700 的专用目录 %s", dir)
	}
	s := &server{dir: dir, demo: demo, sessions: map[string]time.Time{}, pending: map[string]pending{}, slots: make(chan struct{}, 6), tasks: map[string]task{}, run: runCommand,
		uploadDir: filepath.Join(dir, "uploads"), uploads: make(chan struct{}, 2)}
	if demo {
		s.run = simulate
	}
	path := filepath.Join(dir, "token")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		s.token = nonce()
		f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			return nil, e
		}
		_, err = f.WriteString(s.token + "\n")
		if e = f.Close(); e != nil {
			return nil, e
		}
	} else {
		s.token = strings.TrimSpace(string(data))
	}
	if err != nil {
		return nil, err
	}
	if len(s.token) != 64 {
		return nil, errors.New("无效的 token 文件，应为 64 位十六进制字符串")
	}
	if _, err := hex.DecodeString(s.token); err != nil {
		return nil, err
	}
	for file, dest := range map[string]any{"model.json": &s.config, "tasks.json": &s.tasks} {
		b, e := os.ReadFile(filepath.Join(dir, file))
		if os.IsNotExist(e) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if e = strictJSON(b, dest); e != nil {
			return nil, fmt.Errorf("%s: %w", file, e)
		}
	}
	if s.config.Enabled {
		if _, e := s.config.endpoint(); e != nil {
			return nil, e
		}
	}
	for id, t := range s.tasks {
		if !safeName.MatchString(id) || len(t.Argv) == 0 || !filepath.IsAbs(t.Argv[0]) || t.Title == "" {
			return nil, fmt.Errorf("无效的自定义操作 %q，请提供标题和绝对路径", id)
		}
	}
	return s, nil
}

func listenAddress(raw string) (string, bool, error) {
	ap, err := netip.ParseAddrPort(raw)
	if err != nil || ap.Addr().Is4In6() {
		return "", false, fmt.Errorf("-addr 需要 IP 和端口，例如 192.0.2.10:17650、0.0.0.0:17650 或 [::]:17650")
	}
	network := "tcp4"
	if ap.Addr().Is6() {
		network = "tcp6"
	}
	return network, !ap.Addr().IsLoopback(), nil
}

func consoleURLs(bound *net.TCPAddr, scheme string) []string {
	urlFor := func(ip net.IP) string {
		return scheme + "://" + net.JoinHostPort(ip.String(), fmt.Sprint(bound.Port)) + "/"
	}
	if !bound.IP.IsUnspecified() {
		return []string{scheme + "://" + bound.String() + "/"}
	}
	var urls []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if ok && n.IP.IsGlobalUnicast() && (n.IP.To4() != nil) == (bound.IP.To4() != nil) {
			urls = append(urls, urlFor(n.IP))
		}
	}
	return urls
}

// A reverse proxy can terminate HTTPS and forward a different Host to the
// loopback listener. Trust explicit origins, never proxy-supplied origin lists.
type publicOrigins map[string]bool

// As with other flags, explicit command-line values replace the environment.
// systemd has one environment value per name, so support CSV in either form.
func parsePublicOrigins(values []string, env string) (publicOrigins, error) {
	if len(values) == 0 && strings.TrimSpace(env) != "" {
		values = []string{env}
	}
	origins := make(publicOrigins)
	for _, value := range values {
		for _, entry := range strings.Split(value, ",") {
			u, err := parsePublicOrigin(entry)
			if err != nil {
				return nil, err
			}
			origins[u.String()] = true
		}
	}
	return origins, nil
}

func parsePublicOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" ||
		u.User != nil || (u.Path != "" && u.Path != "/") || u.RawPath != "" ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") ||
		strings.ContainsAny(u.Host, "*,;") || strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("-public-origin 每项只能填协议、主机和端口，例如 https://ops.example.com:8443，多个入口用英文逗号分隔")
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return nil, errors.New("-public-origin 端口应为 1 到 65535")
		}
		u.Host = net.JoinHostPort(u.Hostname(), strconv.FormatUint(port, 10))
	}
	u.Path = ""
	u.Host = strings.ToLower(u.Host)
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		u.Host = strings.TrimSuffix(u.Host, ":"+u.Port())
	}
	return u, nil
}

func (origins publicOrigins) hasHost(host string) bool {
	host = strings.ToLower(host)
	return origins["http://"+host] || origins["https://"+host] ||
		(strings.HasSuffix(host, ":80") && origins["http://"+strings.TrimSuffix(host, ":80")]) ||
		(strings.HasSuffix(host, ":443") && origins["https://"+strings.TrimSuffix(host, ":443")])
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "install-service" {
		if err := installService(os.Args[2:]); err != nil && !errors.Is(err, flag.ErrHelp) {
			log.Fatal(err)
		}
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		log.Fatal(err)
	}
	dir := flag.String("data", filepath.Join(home, ".orbitops"), "私有数据目录")
	uploads := flag.String("upload-dir", os.Getenv("ORBITOPS_UPLOAD_DIR"), "上传根目录的绝对路径，默认是数据目录下的 uploads")
	defaultAddr := os.Getenv("ORBITOPS_ADDR")
	if defaultAddr == "" {
		defaultAddr = "127.0.0.1:17650"
	}
	addr := flag.String("addr", defaultAddr, "监听 IP 和端口，例如 0.0.0.0:17650")
	var external []string
	flag.Func("public-origin", "浏览器入口（协议、主机和端口，不含路径），可重复指定或用英文逗号分隔", func(value string) error {
		external = append(external, value)
		return nil
	})
	cert := flag.String("tls-cert", "", "HTTPS 证书文件（PEM）")
	key := flag.String("tls-key", "", "HTTPS 私钥文件（PEM）")
	demo := flag.Bool("demo", false, "模拟主机，绝不执行系统命令")
	show := flag.Bool("show-token", false, "输出当前登录令牌后退出")
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), "安装 systemd 服务：sudo ./orbitops install-service\n安装选项：./orbitops install-service -h\n运行选项：")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if !*demo && runtime.GOOS != "linux" {
		log.Fatal("主机管理需要 Linux。在其他系统上请使用 -demo")
	}
	network, remote, err := listenAddress(*addr)
	if err != nil {
		log.Fatal(err)
	}
	if (*cert == "") != (*key == "") {
		log.Fatal("-tls-cert 和 -tls-key 需要一起指定")
	}
	if *demo {
		*dir = filepath.Join(*dir, "demo")
	}
	s, err := newServer(*dir, *demo)
	if err != nil {
		log.Fatal(err)
	}
	if *show {
		fmt.Println(s.token)
		return
	}
	if *uploads != "" && !s.demo {
		if !filepath.IsAbs(*uploads) || filepath.Clean(*uploads) == "/" || filepath.Clean(*uploads) == s.dir {
			log.Fatal("-upload-dir 请指定独立的绝对目录，不能使用 / 或数据目录本身")
		}
		s.uploadDir = filepath.Clean(*uploads)
	}
	s.remote = remote
	s.publicOrigins, err = parsePublicOrigins(external, os.Getenv("ORBITOPS_PUBLIC_ORIGIN"))
	if err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen(network, *addr)
	if err != nil {
		log.Fatal(err)
	}
	scheme := "http"
	if *cert != "" {
		scheme = "https"
	}
	log.Printf("OrbitOps 监听 %s  登录令牌文件 %s", ln.Addr(), filepath.Join(*dir, "token"))
	for _, url := range consoleURLs(ln.Addr().(*net.TCPAddr), scheme) {
		log.Printf("控制台 %s", url)
	}
	if remote && *cert == "" {
		log.Print("远程 HTTP 未加密，可通过 -tls-cert 和 -tls-key 启用 HTTPS。")
	}
	if *demo {
		log.Print("模拟模式，所有主机数据和执行结果均为示例")
	}
	web := &http.Server{Addr: *addr, Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: 200 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16384}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	web.BaseContext = func(net.Listener) context.Context { return ctx }
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), 35*time.Second)
		defer cancel()
		_ = web.Shutdown(c)
	}()
	if *cert != "" {
		err = web.ServeTLS(ln, *cert, *key)
	} else {
		err = web.Serve(ln)
	}
	if err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
	// Serve returns as soon as the listener closes. Give active uploads time to
	// remove partial files and finish their audit records before main exits.
	<-drained
	s.stopTransfers("")
	s.changing.Lock()
	s.changing.Unlock()
}

func send(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}
func fail(w http.ResponseWriter, code int, msg string) {
	send(w, code, map[string]string{"error": msg})
}
func parse(w http.ResponseWriter, r *http.Request, v any) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil || strictJSON(b, v) != nil {
		fail(w, 400, "请求格式错误或内容过长")
		return false
	}
	return true
}
func (s *server) purge(now time.Time) {
	for key, t := range s.sessions {
		if !now.Before(t) {
			delete(s.sessions, key)
		}
	}
	for k, p := range s.pending {
		if !now.Before(p.Until) || s.sessions[p.Owner].IsZero() {
			delete(s.pending, k)
		}
	}
}

func (s *server) handler() http.Handler {
	root, _ := fs.Sub(ui, "web")
	files := http.FileServer(http.FS(root))
	// A reverse proxy can serve the dashboard and the UI on the same origin.
	// No need to trust a client-supplied Host, Referer or forwarding header.
	ancestors := "'none'"
	if len(s.publicOrigins) != 0 {
		ancestors = "'self'"
	}
	csp := "default-src 'self'; connect-src 'self'; object-src 'none'; frame-ancestors " + ancestors + "; base-uri 'none'; form-action 'self'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", csp)
		h, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			h = r.Host
		}
		publicHost := s.publicOrigins.hasHost(r.Host)
		if !s.remote && !publicHost && h != "localhost" && !net.ParseIP(strings.Trim(h, "[]")).IsLoopback() {
			fail(w, 403, "此主机名未启用。使用反向代理时请设置 -public-origin。")
			return
		}
		// Keep /api/ for existing integrations. The UI uses a distinct prefix
		// so that a shared site's generic /api/ location cannot capture logins.
		if tail, ok := strings.CutPrefix(r.URL.Path, "/orbitops-api/"); ok {
			r.URL.Path = "/api/" + tail
		}
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			files.ServeHTTP(w, r)
			return
		}
		origin := r.Header.Get("Origin")
		// A proxy can rewrite Host to the backend. Accept only exact configured
		// origins for that case, while preserving direct same-origin access.
		direct := !publicHost && (origin == "http://"+r.Host || origin == "https://"+r.Host)
		if len(r.Header.Values("Origin")) > 1 || (origin != "" && !direct && !s.publicOrigins[origin]) {
			send(w, http.StatusForbidden, map[string]string{
				"code":  "origin_mismatch",
				"error": "请求来源不匹配，请核对代理转发的 Host 和端口，并将入口加入 -public-origin 或 ORBITOPS_PUBLIC_ORIGIN。",
			})
			return
		}
		if r.URL.Path == "/api/health" && (r.Method == "GET" || r.Method == "POST") {
			send(w, 200, map[string]string{"service": "OrbitOps", "status": "ok"})
			return
		}
		if r.Method != "POST" {
			fail(w, 405, "仅支持 POST")
			return
		}
		if r.URL.Path != "/api/upload" && r.URL.Path != "/api/upload/chunk" && strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/json" {
			fail(w, 405, "仅支持 JSON POST")
			return
		}
		if r.URL.Path == "/api/login" {
			var in struct{ Token string }
			if !parse(w, r, &in) {
				return
			}
			if subtle.ConstantTimeCompare([]byte(in.Token), []byte(s.token)) != 1 {
				fail(w, 401, "登录令牌不正确")
				return
			}
			key := nonce()
			s.mu.Lock()
			s.purge(time.Now())
			s.sessions[key] = time.Now().Add(sessionLife)
			s.mu.Unlock()
			send(w, 200, map[string]string{"session": key})
			return
		}
		key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		s.mu.Lock()
		s.purge(time.Now())
		allowed := ok && !s.sessions[key].IsZero()
		cfg := s.config
		s.mu.Unlock()
		if !allowed {
			fail(w, 401, "请登录，或重新验证已过期的会话")
			return
		}
		switch r.URL.Path {
		case "/api/logout":
			s.mu.Lock()
			delete(s.sessions, key)
			s.purge(time.Now())
			s.mu.Unlock()
			s.stopTransfers(key)
			send(w, 200, true)
		case "/api/state":
			send(w, 200, map[string]any{"host": hostInfo(s.demo), "model": cfg.public(), "tasks": s.taskTitles(), "demo": s.demo,
				"upload": map[string]any{"directory": s.uploadDir, "maxBytes": maxUploadBytes, "chunkBytes": chunkBytes}})
		case "/api/upload", "/api/upload/start", "/api/upload/chunk", "/api/upload/finish", "/api/upload/cancel":
			select {
			case s.uploads <- struct{}{}:
				defer func() { <-s.uploads }()
				if r.URL.Path == "/api/upload" {
					s.upload(w, r)
				} else {
					s.chunkUpload(w, r, key)
				}
			default:
				fail(w, 429, "正在上传其他文件，请稍后再试")
			}
		case "/api/audit":
			rows, err := s.recentAudit()
			if err != nil {
				fail(w, 500, "无法读取审计文件")
				return
			}
			send(w, 200, rows)
		case "/api/chat", "/api/command", "/api/confirm", "/api/model/test", "/api/model/save":
			select {
			case s.slots <- struct{}{}:
				defer func() { <-s.slots }()
			default:
				fail(w, 429, "正在处理其他任务，请稍后重试")
				return
			}
			switch r.URL.Path {
			case "/api/chat":
				s.chat(w, r, key, cfg)
			case "/api/command":
				s.manual(w, r, key)
			case "/api/confirm":
				s.confirm(w, r, key)
			default:
				s.configure(w, r, cfg)
			}
		default:
			fail(w, 404, "接口不存在")
		}
	})
}
