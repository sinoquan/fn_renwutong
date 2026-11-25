// Package rulesync 负责从 GitHub 拉取任务规则，让站点规则可以脱离程序版本独立更新。
//
// 设计前提：规则由作者维护并验证，用户只消费。所以这里不提供“用户编辑规则”的能力，
// 只做三件事：比对版本、校验下载、落盘到数据目录（升级不覆盖）。
package rulesync

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"gopkg.in/yaml.v3"

	"renwutong/internal/netx"
)

// RepoBase 是规则库的拉取地址：raw 域名，直接返回文件原文。
// 全后端唯一的地址来源，任何 handler 都不许再从 settings 里读仓库地址。
const RepoBase = "https://raw.githubusercontent.com/sinoquan/fn_renwutong/main"

// RepoHome 是规则库的人类可读地址，只用于界面展示（设置页只读展示块、接口 base 字段）。
const RepoHome = "https://github.com/sinoquan/fn_renwutong"

// normalizeLF 把 CRLF 归一化成 LF。
//
// Windows 上 rules/*.yaml 一旦被 git autocrlf 洗成 CRLF，Go 的 yaml 解析块标量会失败，
// loadLocalVersions 就读不出 id —— 本地三百多条规则全被判「新增」，用户一打开就弹巨型弹窗，
// Apply 时同样的校验也会失败、Failed 满屏。所以读本地文件与写盘前都必须归一化。
func normalizeLF(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

// Entry 是 manifest 里的一条规则记录。
type Entry struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Version string `json:"version"`
	File    string `json:"file"`
	SHA256  string `json:"sha256,omitempty"`
	Note    string `json:"note,omitempty"`
}

// Manifest 是仓库根目录的 manifest.json。
type Manifest struct {
	Version   string  `json:"version"`
	UpdatedAt string  `json:"updatedAt"`
	Rules     []Entry `json:"rules"`
}

// Item 是一次更新检查里单个站点的结论。
type Item struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	LocalVer  string `json:"localVersion"`
	RemoteVer string `json:"remoteVersion"`
	State     string `json:"state"` // new | outdated | same
	Note      string `json:"note,omitempty"`
}

// CheckResult 是检查更新的返回值。
type CheckResult struct {
	ManifestVersion string `json:"manifestVersion"`
	ManifestAt      string `json:"manifestAt"`
	New             int    `json:"new"`
	Outdated        int    `json:"outdated"`
	Same            int    `json:"same"`
	Items           []Item `json:"items"`
}

// ApplyResult 是执行更新的返回值。
type ApplyResult struct {
	Updated int      `json:"updated"`
	Added   int      `json:"added"`
	Removed int      `json:"removed"`
	Failed  []string `json:"failed"`
	Reload  bool     `json:"reload"`
	// Changed 是本次真正落盘成功的站点 id 列表，供前端把「本次更新过的站点」排到最前。
	// 纯视图态，后端不落库（什么时候算「本轮」结束只有用户交互才知道）。
	Changed []string `json:"changed"`
	// RetriedOK 是"第一次失败、重试成功"的条数，StillFailed 是重试后仍失败的条数。
	// 只进日志，不进界面 —— 用户不需要知道我们内部重试了几次。
	RetriedOK   int `json:"retriedOk"`
	StillFailed int `json:"stillFailed"`
}

// applyRetryPause 是失败项重试前的等待。失败几乎全是瞬时网络错误
// （EOF / TLS handshake timeout），隔两三秒再打一次大概率能过。
// 声明成变量而不是常量：测试里要把它置 0，否则每个用例白等 2.5 秒。
var applyRetryPause = 2500 * time.Millisecond

// Service 持有数据目录与网络客户端。
type Service struct {
	client  *netx.Client
	dataDir string
	progDir string
	lastErr string
	lastAt  int64
	// 进度只用于「用户点了立即更新」这一条链路的前端展示：
	// done/total 是下载循环的计数器，Apply 开始时置 total，每下完一条 done+1，结束后清零。
	//
	// 用 atomic 而不是 mutex：前端会每 300ms 轮询一次进度，绝不能让它跟更新线程抢 rulesMu。
	progressDone  int64
	progressTotal int64
}

func New(client *netx.Client, dataDir, progDir string) *Service {
	return &Service{client: client, dataDir: dataDir, progDir: progDir}
}

// LocalRulesDir 是下载更新写入的位置。放在数据目录，
// 这样升级程序包时不会被自带的 rules/ 覆盖掉用户已更新的规则。
func (s *Service) LocalRulesDir() string {
	return filepath.Join(s.dataDir, "rules")
}

// loadLocalVersions 读本地规则的 id → version。
//
// 目录顺序必须与 cmd/main.go 里 sites.LoadRuleDir 的注册顺序逐字一致：
// 后读的覆盖先读的，注册也是后注册的覆盖先注册的。
// 两者一旦相反（曾经就是反的），比对用的版本与实际生效的版本会分叉：
// rules/ourbits.yaml=1.0.1 而 rules-extra/ourbits.yaml=1.0.0 时，
// 比对误判「1.0.0 → 1.0.1 待更新」，首装就弹一条假差异（QA Q-01）。
func (s *Service) loadLocalVersions() map[string]string {
	out := map[string]string{}
	// 程序自带的 rules-extra/、rules/ 与数据目录里的 rules/ 都算本地已有，
	// 否则规则库里那 300 条会被全部误判成“新增”，用户点一次更新就重下一遍。
	for _, dir := range []string{
		filepath.Join(s.progDir, "rules-extra"),
		filepath.Join(s.progDir, "rules"),
		s.LocalRulesDir(),
	} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				continue
			}
			// 读本地规则前先归一化换行，否则 CRLF 文件解析失败会被误判成「新增」。
			b = normalizeLF(b)
			var head struct {
				ID      string `yaml:"id"`
				Version string `yaml:"version"`
			}
			if err := yaml.Unmarshal(b, &head); err != nil || head.ID == "" {
				continue
			}
			out[head.ID] = head.Version
		}
	}
	return out
}

// isLocalPath 判断仓库地址是不是本地目录（开发调试用，省得每次都推 GitHub）。
func isLocalPath(base string) bool {
	if strings.HasPrefix(base, "file://") {
		return true
	}
	return !strings.Contains(base, "://")
}

// fetch 按地址取一段字节。本地路径直接读文件，其余走统一网络层（含代理）。
func (s *Service) fetch(base, rel string, limit int64) ([]byte, error) {
	if isLocalPath(base) {
		p := base
		if strings.HasPrefix(p, "file://") {
			p = strings.TrimPrefix(p, "file://")
		}
		return os.ReadFile(filepath.Join(p, filepath.FromSlash(rel)))
	}
	full := strings.TrimRight(base, "/") + "/" + strings.TrimLeft(rel, "/")
	u, err := url.Parse(full)
	if err != nil {
		return nil, fmt.Errorf("规则地址无法解析")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", full, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "renwutong/2.0")
	req.Header.Set("Accept", "application/json,text/plain,*/*")
	resp, err := s.client.Do(req, []string{u.Hostname()}, "")
	if err != nil {
		return nil, fmt.Errorf("无法连接规则库（网络或代理问题，不是地址写错）：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 404 {
		return nil, fmt.Errorf("规则库地址不存在（404），请检查仓库地址")
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("规则库返回 HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return nil, err
	}
	return b, nil
}

// Check 拉 manifest 并与本地版本比对，不写入任何文件。
func (s *Service) Check(base string) (*CheckResult, *Manifest, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		return nil, nil, fmt.Errorf("还没有配置规则库地址")
	}
	b, err := s.fetch(base, "manifest.json", 4<<20)
	if err != nil {
		s.lastErr = err.Error()
		return nil, nil, err
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, nil, fmt.Errorf("manifest.json 格式不正确：%w", err)
	}
	local := s.loadLocalVersions()
	res := &CheckResult{ManifestVersion: m.Version, ManifestAt: m.UpdatedAt}
	for _, e := range m.Rules {
		it := Item{ID: e.ID, Name: e.Name, RemoteVer: e.Version, Note: e.Note}
		lv, ok := local[e.ID]
		it.LocalVer = lv
		switch {
		case !ok:
			it.State = "new"
			res.New++
		case lv != e.Version:
			it.State = "outdated"
			res.Outdated++
		default:
			it.State = "same"
			res.Same++
		}
		res.Items = append(res.Items, it)
	}
	sort.SliceStable(res.Items, func(i, j int) bool {
		rank := map[string]int{"new": 0, "outdated": 1, "same": 2}
		if rank[res.Items[i].State] != rank[res.Items[j].State] {
			return rank[res.Items[i].State] < rank[res.Items[j].State]
		}
		return res.Items[i].Name < res.Items[j].Name
	})
	s.lastAt = time.Now().Unix()
	s.lastErr = ""
	return res, &m, nil
}

// Apply 下载所有变更的规则并落盘。只写通过校验的文件：
// 必须能解析成规则包、id 与清单一致、sha256 对得上。
//
// 落盘失败的项会**只重试一次**（见 applyRetryPause）。首装 310 条串行下载
// 在弱网下实测会掉 20 条，全是瞬时错误；不重试的话新用户第一天就带着
// 少 6% 的规则库在跑，而首装分支会标记"今日已检查"，他当天再也不会被提示。
//
// 重试只针对失败项：成功项绝不重下，否则 310 条要跑两遍十分钟。
// ApplyProgress 返回当前更新进度；total==0 表示没有正在进行的更新。
//
// 只读 atomic，**不碰 rulesMu**：前端每 300ms 打一次这个接口，
// 加锁会跟正在下载的更新线程互相等，反而拖慢更新本身。
func (s *Service) ApplyProgress() (done, total int) {
	total = int(atomic.LoadInt64(&s.progressTotal))
	if total <= 0 {
		return 0, 0 // 没有正在进行的更新，把 done 也规整成 0，避免残留值误导
	}
	done = int(atomic.LoadInt64(&s.progressDone))
	if done < 0 {
		done = 0
	}
	if done > total {
		done = total
	}
	return done, total
}

func (s *Service) Apply(base string, m *Manifest) (*ApplyResult, error) {
	if m == nil {
		return nil, fmt.Errorf("缺少规则清单")
	}
	dir := s.LocalRulesDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("无法创建规则目录：%w", err)
	}
	local := s.loadLocalVersions()
	out := &ApplyResult{Failed: []string{}}

	// 先把"需要下载的"挑出来：版本一致的一条都不碰。
	todo := make([]Entry, 0, len(m.Rules))
	for _, e := range m.Rules {
		if e.ID == "" || e.File == "" {
			continue
		}
		if lv, ok := local[e.ID]; ok && lv == e.Version {
			continue
		}
		todo = append(todo, e)
	}

	// 进度上报：todo 为空时**不启动**（否则前端会看到一个永远 0/0 的「正在更新」）。
	// defer 保证异常路径也不留脏值（包括后面重试/删除阶段 panic 的情况）。
	if len(todo) > 0 {
		atomic.StoreInt64(&s.progressTotal, int64(len(todo)))
		atomic.StoreInt64(&s.progressDone, 0)
		defer func() {
			atomic.StoreInt64(&s.progressDone, 0)
			atomic.StoreInt64(&s.progressTotal, 0)
		}()
	}

	reasons := make(map[string]string, len(todo))
	failed := make([]Entry, 0, 4)
	for _, e := range todo {
		reason := s.applyOne(dir, base, e, local, out)
		// 失败也计 1：进度条不能卡在 11/12 不动（用户会以为卡死）。
		atomic.AddInt64(&s.progressDone, 1)
		if reason != "" {
			reasons[e.ID] = reason
			failed = append(failed, e)
		}
	}

	if len(failed) > 0 {
		if applyRetryPause > 0 {
			time.Sleep(applyRetryPause)
		}
		still := make([]Entry, 0, len(failed))
		for _, e := range failed {
			if reason := s.applyOne(dir, base, e, local, out); reason != "" {
				reasons[e.ID] = reason
				still = append(still, e)
				continue
			}
			out.RetriedOK++
			delete(reasons, e.ID)
		}
		failed = still
	}

	for _, e := range failed {
		out.Failed = append(out.Failed, e.ID+"："+reasons[e.ID])
	}
	out.StillFailed = len(out.Failed)

	// 下架的规则要真删掉，否则本地缓存会永远留着它。
	// data/rules 的优先级高于包内 rules/，留着等于"这个站删不掉"。
	// 只在清单里没有该 id 时删，且只删 <id>.yaml 这种受管文件，不动用户自己放的东西。
	if out.StillFailed == 0 {
		want := make(map[string]bool, len(m.Rules))
		for _, e := range m.Rules {
			want[e.ID] = true
		}
		if ents, derr := os.ReadDir(dir); derr == nil {
			for _, de := range ents {
				if de.IsDir() || !strings.HasSuffix(de.Name(), ".yaml") {
					continue
				}
				id := strings.TrimSuffix(de.Name(), ".yaml")
				if want[id] {
					continue
				}
				if err := os.Remove(filepath.Join(dir, de.Name())); err == nil {
					out.Removed++
				}
			}
		}
	}

	out.Reload = out.Updated+out.Added+out.Removed > 0
	return out, nil
}

// applyOne 处理一条规则。返回空串表示成功，非空串是给用户看的失败原因。
func (s *Service) applyOne(dir, base string, e Entry, local map[string]string, out *ApplyResult) string {
	raw, err := s.fetch(base, e.File, 2<<20)
	if err != nil {
		return err.Error()
	}
	if e.SHA256 != "" {
		sum := sha256.Sum256(raw)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), e.SHA256) {
			return "校验和不匹配，已跳过"
		}
	}
	// 校验和是对下载到的原始字节算的（与 manifest 一致），
	// 之后统一归一化成 LF 再解析与落盘，保证本地规则文件永远是 LF。
	raw = normalizeLF(raw)
	var head struct {
		ID    string `yaml:"id"`
		Name  string `yaml:"name"`
		Steps []struct {
			URL string `yaml:"url"`
		} `yaml:"steps"`
		// 格式 v2 的规则可以只有 tasks[]、没有站点级 steps。
		// 不认这一层的话，所有多任务规则都会被判「缺少执行步骤」而下载失败。
		Tasks []struct {
			Key   string `yaml:"key"`
			Steps []struct {
				URL string `yaml:"url"`
			} `yaml:"steps"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(raw, &head); err != nil {
		return "规则格式不正确"
	}
	if head.ID != e.ID {
		return "规则内部 id 与清单不一致"
	}
	// 有没有可执行步骤：站点级 steps 或任一 task 的 steps 都算。
	hasSteps := len(head.Steps) > 0
	for _, t := range head.Tasks {
		if len(t.Steps) > 0 {
			hasSteps = true
			break
		}
	}
	if head.Name == "" || !hasSteps {
		return "规则缺少名称或执行步骤"
	}
	if err := os.WriteFile(filepath.Join(dir, e.ID+".yaml"), raw, 0o644); err != nil {
		return "写入失败"
	}
	if _, existed := local[e.ID]; existed {
		out.Updated++
	} else {
		out.Added++
	}
	out.Changed = append(out.Changed, e.ID)
	// 立即记进 local：同一次 Apply 里若清单重复出现同一个 id，
	// 第二次会被当成"已存在"而不是"新增"。
	local[e.ID] = e.Version
	return ""
}

// LastError 返回最近一次检查失败的原因，供设置页展示。
func (s *Service) LastError() string { return s.lastErr }

// LastAt 返回最近一次成功检查的时间。
func (s *Service) LastAt() int64 { return s.lastAt }
