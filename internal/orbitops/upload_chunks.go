package orbitops

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const chunkBytes = 512 << 10
const uploadIdle = 3 * time.Minute

type uploadKey struct{ owner, id string }
type uploadSpec struct {
	ID, Directory, Name string
	Size                int64
}

type transfer struct {
	spec    uploadSpec
	target  *incomingFile
	offset  int64
	updated time.Time
	timer   *time.Timer
}

type uploadTable struct {
	mu     sync.Mutex
	active map[uploadKey]*transfer
	// Retain a bounded set of receipts in case the proxy lost a finish response.
	recent []uploadReceipt
}

type uploadReceipt struct {
	key   uploadKey
	reply uploadReply
}

func (s *server) chunkUpload(w http.ResponseWriter, r *http.Request, owner string) {
	var spec uploadSpec
	var offset int64
	var data []byte
	action := strings.TrimPrefix(r.URL.Path, "/api/upload/")
	if action == "chunk" {
		if strings.Split(r.Header.Get("Content-Type"), ";")[0] != "application/octet-stream" {
			fail(w, 415, "请使用二进制分块上传。")
			return
		}
		defer uploadDeadline(w, r)()
		q := r.URL.Query()
		spec.ID = q.Get("id")
		var err error
		offset, err = strconv.ParseInt(q.Get("offset"), 10, 64)
		if err != nil || offset < 0 || offset%chunkBytes != 0 {
			fail(w, 400, "上传位置无效。")
			return
		}
		// Buffer only one bounded block per request. Never hold the transfer
		// lock while waiting for the browser or the proxy.
		data, err = io.ReadAll(http.MaxBytesReader(w, r.Body, chunkBytes))
		if err != nil || len(data) == 0 {
			fail(w, 400, "上传分块不完整或过大。")
			return
		}
	} else if !parse(w, r, &spec) {
		return
	}
	if _, err := hex.DecodeString(spec.ID); len(spec.ID) != 32 || err != nil || spec.ID != strings.ToLower(spec.ID) {
		fail(w, 400, "无效的上传编号。")
		return
	}
	reply := s.applyChunk(r.Context(), owner, action, spec, offset, data)
	send(w, reply.code, reply.data)
}

func uploadOffset(n int64) uploadReply {
	return uploadReply{200, map[string]int64{"offset": n}}
}

func (s *server) applyChunk(ctx context.Context, owner, action string, spec uploadSpec, offset int64, data []byte) uploadReply {
	t := &s.transfers
	t.mu.Lock()
	defer t.mu.Unlock()
	// A logout may have raced a request that was still receiving its body.
	s.mu.Lock()
	valid := time.Now().Before(s.sessions[owner])
	s.mu.Unlock()
	if !valid {
		return uploadError(401, "会话已过期，请重新登录。")
	}
	if ctx.Err() != nil {
		return uploadError(400, "上传已取消。")
	}
	key := uploadKey{owner, spec.ID}
	x := t.active[key]
	if x == nil {
		for _, receipt := range t.recent {
			if receipt.key == key {
				if action == "finish" {
					return receipt.reply
				}
				return uploadError(409, "该上传已结束，请核对操作记录。")
			}
		}
		if action != "start" {
			return uploadError(404, "上传已过期或已取消，请重新上传。")
		}
		if spec.Size <= 0 {
			return uploadError(400, "分块上传需要指定文件大小。")
		}
		if spec.Size > maxUploadBytes {
			return uploadError(413, uploadTooLarge)
		}
		if len(t.active) >= cap(s.uploads) {
			return uploadError(429, "正在上传其他文件，请稍后重试。")
		}
		f, reply := s.beginUpload(spec.Directory, spec.Name)
		if f == nil {
			return reply
		}
		x = &transfer{spec: spec, target: f, updated: time.Now()}
		if t.active == nil {
			t.active = make(map[uploadKey]*transfer)
		}
		t.active[key] = x
		x.timer = time.AfterFunc(uploadIdle, func() {
			t.mu.Lock()
			defer t.mu.Unlock()
			if t.active[key] != x {
				return
			}
			if left := uploadIdle - time.Since(x.updated); left > 0 {
				x.timer.Reset(left)
				return
			}
			s.discardTransfer(key, x)
		})
		return uploadOffset(0)
	}
	switch action {
	case "start":
		if spec != x.spec {
			return uploadError(409, "上传编号与文件信息不匹配。")
		}
		return uploadOffset(x.offset)
	case "chunk":
		if offset > x.offset || offset >= x.spec.Size {
			return uploadError(409, "分块顺序错误，请重新上传。")
		}
		if int64(len(data)) != min(int64(chunkBytes), x.spec.Size-offset) {
			return uploadError(400, "分块长度不匹配，请重新上传。")
		}
		if offset < x.offset {
			// Acknowledgement lost. A replay can only confirm identical bytes.
			prev := make([]byte, len(data))
			if _, err := x.target.file.ReadAt(prev, offset); err != nil || !bytes.Equal(data, prev) {
				return uploadError(409, "分块内容与已接收的数据不一致。")
			}
		} else {
			if _, err := x.target.file.WriteAt(data, offset); err != nil {
				s.discardTransfer(key, x)
				return uploadError(500, "文件写入失败，请检查磁盘空间。")
			}
			x.offset += int64(len(data))
		}
		x.updated = time.Now()
		return uploadOffset(x.offset)
	case "finish":
		if x.offset != x.spec.Size {
			return uploadError(409, "文件尚未传输完整。")
		}
		x.timer.Stop()
		delete(t.active, key)
		reply := s.endUpload(x.target, x.target.commit(ctx, x.offset))
		if len(t.recent) == 8 {
			t.recent = t.recent[1:]
		}
		t.recent = append(t.recent, uploadReceipt{key, reply})
		return reply
	case "cancel":
		s.discardTransfer(key, x)
		return uploadReply{200, true}
	}
	return uploadError(404, "接口不存在。")
}

// Caller holds the transfer lock. Never unlink a published file on cancellation.
func (s *server) discardTransfer(key uploadKey, x *transfer) {
	x.timer.Stop()
	delete(s.transfers.active, key)
	s.endUpload(x.target, uploadError(400, "上传已取消。"))
}

func (s *server) stopTransfers(owner string) {
	t := &s.transfers
	t.mu.Lock()
	defer t.mu.Unlock()
	for key, x := range t.active {
		if owner == "" || key.owner == owner {
			s.discardTransfer(key, x)
		}
	}
}
