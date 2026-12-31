package orbitops

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const maxUploadBytes int64 = 100 << 20
const maxUploadBody = maxUploadBytes + (1 << 20)
const uploadTooLarge = "单个文件不能超过 100 MiB。"

const duplicateUpload = "同名文件已存在，原文件已保留。请先核对文件，或更换子目录再上传。"

type uploadReply struct {
	code int
	data any
}

func uploadError(code int, message string) uploadReply {
	return uploadReply{code, map[string]string{"error": message}}
}

// Only authenticated upload requests can extend the normal API read timeout.
func uploadDeadline(w http.ResponseWriter, r *http.Request) func() {
	controller := http.NewResponseController(w)
	deadline := time.Now().Add(10 * time.Minute)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline.Add(30 * time.Second))
	// On service shutdown, unblock reads from clients that have stopped sending.
	interrupted := make(chan struct{})
	stop := context.AfterFunc(r.Context(), func() {
		_ = controller.SetReadDeadline(time.Now())
		close(interrupted)
	})
	return func() {
		if !stop() {
			<-interrupted
		}
	}
}

// Preserve the multipart endpoint for small files and existing clients.
func (s *server) upload(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > maxUploadBody {
		fail(w, 413, uploadTooLarge)
		return
	}
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "multipart/form-data" {
		fail(w, 415, "请使用 multipart/form-data 上传文件。")
		return
	}
	defer uploadDeadline(w, r)()
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBody)
	reply := s.multipartUpload(r)
	// A streaming HTTP proxy may still be sending the request when we detect a
	// duplicate. Closing the socket early masks the JSON error as a gateway 502.
	if reply.code != 200 && r.Context().Err() == nil {
		_, _ = io.Copy(io.Discard, r.Body)
	}
	send(w, reply.code, reply.data)
}

func (s *server) multipartUpload(r *http.Request) uploadReply {
	reader, err := r.MultipartReader()
	if err != nil {
		return uploadError(400, "无效的上传表单。")
	}
	part, err := reader.NextRawPart()
	var dir string
	if err == nil && part.FormName() == "directory" && part.FileName() == "" {
		b, readErr := io.ReadAll(io.LimitReader(part, 1025))
		if readErr != nil || len(b) > 1024 {
			return uploadError(400, "上传子目录无效或超过 1024 字节。")
		}
		dir = string(b)
		part, err = reader.NextRawPart()
	}
	if err != nil || part.FormName() != "file" {
		return uploadError(400, "请选择要上传的文件。")
	}
	// Part.FileName strips directory components on some systems.
	_, params, err := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
	if err != nil {
		return uploadError(400, "文件名无效。")
	}
	f, reply := s.beginUpload(dir, params["filename"])
	if f == nil {
		return reply
	}
	n, err := io.Copy(f.file, io.LimitReader(part, maxUploadBytes+1))
	var tooLarge *http.MaxBytesError
	var disk *os.PathError
	switch {
	case n > maxUploadBytes || errors.As(err, &tooLarge):
		reply = uploadError(413, uploadTooLarge)
	case errors.As(err, &disk):
		reply = uploadError(500, "文件写入失败，请检查磁盘空间。")
	case err != nil:
		reply = uploadError(400, "上传中断或未收到完整文件。")
	default:
		if _, err := reader.NextRawPart(); err != io.EOF {
			reply = uploadError(400, "每个上传请求只接受一个文件。")
		} else {
			reply = f.commit(r.Context(), n)
		}
	}
	return s.endUpload(f, reply)
}

func validUploadText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsAny(s, "\\:") && strings.IndexFunc(s, unicode.IsControl) < 0
}

type incomingFile struct {
	event     command
	start     time.Time
	dest      *os.Root
	file      *os.File
	tmp, name string
}

func (s *server) beginUpload(directory, name string) (*incomingFile, uploadReply) {
	dir := strings.TrimSuffix(strings.TrimSpace(directory), "/")
	if len(directory) > 1024 || (directory != "" && (dir == "" || !fs.ValidPath(dir) || dir == "." || !validUploadText(dir))) {
		return nil, uploadError(400, "请填写相对上传目录的子路径，例如 releases/v1，不能包含 .. 或绝对路径。")
	}
	if len(name) > 255 || strings.TrimSpace(name) == "" || name == "." || name == ".." || strings.Contains(name, "/") || !validUploadText(name) {
		return nil, uploadError(400, "文件名无效，不能包含路径、控制字符或超过 255 字节。")
	}
	f := &incomingFile{name: name, start: time.Now(), event: command{Title: "上传文件", Display: filepath.Join(s.uploadDir, dir, name), Write: true}}
	if err := s.record(f.event, "开始", 0); err != nil {
		return nil, uploadError(500, "无法写入审计记录，未保存文件。")
	}
	if reply := f.open(s.uploadDir, dir); reply.code != 0 {
		return nil, s.endUpload(f, reply)
	}
	return f, uploadReply{}
}

// Keep a handle on the validated destination for the whole transfer.
func (f *incomingFile) open(base, dir string) uploadReply {
	if err := os.MkdirAll(base, 0700); err != nil {
		return uploadError(500, "无法创建上传根目录，请检查服务账户权限。")
	}
	info, err := os.Lstat(base)
	if err != nil || !info.IsDir() {
		return uploadError(403, "上传根目录无效，不能使用符号链接。")
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return uploadError(500, "无法打开上传目录，请检查服务账户权限。")
	}
	if dir == "" {
		f.dest = root
	} else {
		defer root.Close()
		sub := filepath.FromSlash(dir)
		if err := root.MkdirAll(sub, 0700); err != nil {
			return uploadError(400, "无法创建子目录，请检查路径和权限。")
		}
		f.dest, err = root.OpenRoot(sub)
		if err != nil {
			return uploadError(403, "无法访问指定子目录。")
		}
	}
	if _, err := f.dest.Lstat(f.name); err == nil {
		return uploadError(409, duplicateUpload)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return uploadError(500, "无法检查目标文件，请检查目录权限。")
	}
	tmp := ".orbitops-" + nonce() + ".part"
	f.file, err = f.dest.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return uploadError(500, "无法写入目标目录，请检查服务账户权限和磁盘空间。")
	}
	f.tmp = tmp
	return uploadReply{}
}

func (f *incomingFile) commit(ctx context.Context, size int64) uploadReply {
	if err := f.file.Sync(); err != nil {
		return uploadError(500, "保存失败，请检查磁盘空间。")
	}
	err := f.file.Close()
	f.file = nil
	if err != nil {
		return uploadError(500, "无法完成文件写入。")
	}
	if ctx.Err() != nil {
		return uploadError(400, "上传已取消。")
	}
	// Link publishes the completed file atomically, even if another transfer
	// took the same name after the initial check.
	if err := f.dest.Link(f.tmp, f.name); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return uploadError(409, duplicateUpload)
		}
		return uploadError(500, "无法保存文件，请检查目录权限及文件系统是否支持硬链接。")
	}
	return uploadReply{200, map[string]any{"name": f.name, "path": f.event.Display, "size": size}}
}

func (s *server) endUpload(f *incomingFile, reply uploadReply) uploadReply {
	if f.file != nil {
		f.file.Close()
	}
	if f.tmp != "" {
		f.dest.Remove(f.tmp)
	}
	if f.dest != nil {
		f.dest.Close()
	}
	state := "失败"
	if reply.code == 200 {
		state = "成功"
	}
	if err := s.record(f.event, state, time.Since(f.start).Milliseconds()); err != nil && reply.code == 200 {
		reply.data.(map[string]any)["warning"] = "文件已保存，但未能写入完成记录，请检查审计目录。"
	}
	return reply
}
