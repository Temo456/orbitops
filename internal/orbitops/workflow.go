package orbitops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type pending struct {
	Owner string
	Plan  plan
	Until time.Time
}
type response struct {
	Text    string     `json:"text"`
	ID      string     `json:"id,omitempty"`
	Until   *time.Time `json:"until,omitempty"`
	Plan    *plan      `json:"plan,omitempty"`
	Results []result   `json:"results,omitempty"`
	Note    string     `json:"note,omitempty"`
}
type auditRow struct {
	Time    time.Time `json:"time"`
	Title   string    `json:"title"`
	Command string    `json:"command"`
	State   string    `json:"state"`
	Write   bool      `json:"write"`
	MS      int64     `json:"ms"`
}

func (s *server) record(c command, state string, ms int64) error {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	file := filepath.Join(s.dir, "audit.jsonl")
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	err = json.NewEncoder(f).Encode(auditRow{time.Now(), c.Title, c.Display, state, c.Write, ms})
	if err != nil {
		return err
	}
	return f.Sync()
}

func (s *server) recentAudit() ([]auditRow, error) {
	s.auditMu.Lock()
	defer s.auditMu.Unlock()
	rows := []auditRow{}
	f, err := os.Open(filepath.Join(s.dir, "audit.jsonl"))
	if os.IsNotExist(err) {
		return rows, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > 512*1024 {
		if _, err = f.Seek(-512*1024, io.SeekEnd); err != nil {
			return nil, err
		}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(string(b), "\n")
	for i := len(lines) - 1; i >= 0 && len(rows) < 150; i-- {
		var row auditRow
		if json.Unmarshal([]byte(lines[i]), &row) == nil {
			rows = append(rows, row)
		}
	}
	return rows, nil
}
func (s *server) chat(w http.ResponseWriter, r *http.Request, key string, cfg modelConfig) {
	var in chatInput
	if !parse(w, r, &in) {
		return
	}
	in.Message = strings.TrimSpace(in.Message)
	if len(in.Message) == 0 || len(in.Message) > 6000 || len(in.History) > 12 {
		fail(w, 400, "请输入有效的运维请求，限 6000 字节")
		return
	}
	var d decision
	var err error
	if cfg.Enabled {
		d, err = cfg.decide(r.Context(), in, s.taskTitles())
	} else {
		d = s.builtin(in.Message)
	}
	if err != nil {
		fail(w, 422, err.Error())
		return
	}
	if len(d.Actions) == 0 {
		if d.Message == "" {
			d.Message = "请补充想要查询或修改的具体目标。"
		}
		send(w, 200, response{Text: d.Message})
		return
	}
	p, err := s.build(d.Actions)
	if err != nil {
		fail(w, 422, err.Error())
		return
	}
	if p.changesHost() {
		s.requestApproval(w, key, p)
		return
	}
	out := s.execute(r.Context(), p)
	if cfg.Enabled && cfg.Analyze && len(out.Results) > 0 {
		note, e := cfg.summarize(r.Context(), in.Message, out.Results)
		if e != nil {
			out.Note = "模型解读不可用，请查看原始输出。"
		} else {
			out.Note = note
		}
	}
	send(w, 200, out)
}

func (s *server) recordChanges(p plan, state string) error {
	for _, c := range p.Steps {
		if c.Write {
			if err := s.record(c, state, 0); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *server) requestApproval(w http.ResponseWriter, key string, p plan) {
	text := "请核对以下命令和影响。确认后我会按顺序执行。"
	id := nonce()
	until := time.Now().Add(approvalLife)
	s.mu.Lock()
	if len(s.pending) >= 100 {
		s.mu.Unlock()
		fail(w, 429, "待确认操作过多，请处理后再试")
		return
	}
	s.pending[id] = pending{key, p, until}
	s.mu.Unlock()
	if p.Sensitive {
		text = "检测到敏感命令，尚未执行。请核对目标主机、完整命令和影响。"
		if err := s.recordChanges(p, "待确认"); err != nil {
			s.mu.Lock()
			delete(s.pending, id)
			s.mu.Unlock()
			fail(w, 500, "无法写入审计，未提交命令。")
			return
		}
	}
	send(w, 200, response{Text: text, ID: id, Until: &until, Plan: &p})
}

func (s *server) confirm(w http.ResponseWriter, r *http.Request, key string) {
	var in struct {
		ID      string `json:"id"`
		Approve *bool  `json:"approve"`
		Phrase  string `json:"phrase"`
	}
	if !parse(w, r, &in) {
		return
	}
	if in.Approve == nil {
		fail(w, 400, "请明确确认或取消")
		return
	}
	s.mu.Lock()
	p, ok := s.pending[in.ID]
	ok = ok && p.Owner == key && time.Now().Before(p.Until)
	if ok && *in.Approve && p.Plan.Sensitive && in.Phrase != "确认执行" {
		s.mu.Unlock()
		fail(w, 400, "请在敏感命令确认框中输入「确认执行」")
		return
	}
	if ok {
		delete(s.pending, in.ID)
	}
	s.mu.Unlock()
	if !ok {
		fail(w, 409, "操作已过期或已处理，请重新发送指令")
		return
	}
	if !*in.Approve {
		if err := s.recordChanges(p.Plan, "已取消"); err != nil {
			fail(w, 500, "已取消，未执行命令。取消记录写入失败，请检查审计目录。")
			return
		}
		send(w, 200, response{Text: "已取消，未执行任何命令。"})
		return
	}
	s.runChange(w, p.Plan)
}

func (s *server) runChange(w http.ResponseWriter, p plan) {
	if !s.changing.TryLock() {
		fail(w, 409, "当前有其他变更正在进行，请稍后重新提交")
		return
	}
	defer s.changing.Unlock()
	if p.Sensitive {
		if err := s.recordChanges(p, "已确认"); err != nil {
			fail(w, 500, "无法写入确认记录，未执行命令。")
			return
		}
	}
	// Finish and audit even if the browser disconnects.
	send(w, 200, s.execute(context.Background(), p))
}
func (s *server) execute(parent context.Context, p plan) response {
	ctx, cancel := context.WithTimeout(parent, 90*time.Second)
	defer cancel()
	out := response{Text: "查询完成"}
	for _, c := range p.Steps {
		if ctx.Err() != nil {
			out.Text = "已超时，剩余步骤未执行。请复查主机状态。"
			break
		}
		if err := s.record(c, "开始", 0); err != nil {
			out.Text = "审计写入失败，已停止。请检查磁盘和目录权限。"
			break
		}
		res := s.run(ctx, c)
		out.Results = append(out.Results, res)
		state := "成功"
		if !res.OK {
			state = "失败"
		}
		if err := s.record(c, state, res.MS); err != nil {
			out.Text = "结果写入审计失败，已停止后续步骤。请复查主机状态。"
			break
		}
		if !res.OK {
			out.Text = "执行遇到错误，后续步骤已停止。"
			if p.changesHost() {
				out.Text += "已执行的变更可能生效，请复查实际状态。"
			}
			break
		}
		if c.Manual {
			out.Text = "命令执行完成。"
			if s.demo {
				out.Text = "模拟完成，未执行真实命令。"
			}
		} else if c.Write {
			out.Text = "变更命令已完成，请核对执行结果。"
		}
	}
	return out
}

func (s *server) configure(w http.ResponseWriter, r *http.Request, old modelConfig) {
	var next modelConfig
	if !parse(w, r, &next) {
		return
	}
	next.Base = strings.TrimRight(strings.TrimSpace(next.Base), "/")
	next.Model = strings.TrimSpace(next.Model)
	if next.KeepKey {
		if old.Base != next.Base && old.Key != "" {
			fail(w, 400, "模型地址已改变，请重新填写密钥或清空旧密钥")
			return
		}
		next.Key = old.Key
	}
	next.KeepKey = false
	if len(next.Key) > 4096 || len(next.Model) > 256 {
		fail(w, 400, "模型配置过长")
		return
	}
	test := r.URL.Path == "/api/model/test"
	if next.Enabled || test || next.Base != "" {
		if _, e := next.endpoint(); e != nil {
			fail(w, 400, e.Error())
			return
		}
	}
	if test {
		if e := next.probe(r.Context()); e != nil {
			fail(w, 422, e.Error())
			return
		}
		send(w, 200, true)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.config != old {
		fail(w, 409, "配置已更新，请刷新页面再试")
		return
	}
	b, _ := json.MarshalIndent(next, "", "  ")
	if err := writePrivate(filepath.Join(s.dir, "model.json"), b); err != nil {
		fail(w, 500, "无法保存模型配置")
		return
	}
	s.config = next
	send(w, 200, next.public())
}

var errModel = errors.New("内网模型未返回有效的操作 JSON。请核对模型和聊天模板，或切换到内置指令。")
