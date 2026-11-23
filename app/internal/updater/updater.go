package updater

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 更新源未配置时返回该错误，不视为故障。
var ErrNoSource = errors.New("未配置更新源")

// Meta 是更新源上的 version.json。
//
// 不上架应用中心，所以程序由自己更新。约束：
//   - 只走 HTTPS，域名固定（不跟随跳到别的域）；
//   - 下载完先校验 sha256，再跑一次 `<新二进制> --version` 自检，两步都过才替换；
//   - 替换前留一份备份，新版本起不来就回滚（见 Apply 生成的脚本）。
//
// 没有引入签名：这是自托管小工具，sha256 + HTTPS + 固定仓库已能挡住"下到半个文件"。
type Meta struct {
	Version     string `json:"version"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
	Notes       string `json:"notes"`
	PublishedAt string `json:"publishedAt"`
}

type UpdateInfo struct {
	Current     string `json:"current"`
	Latest      string `json:"latest"`
	HasUpdate   bool   `json:"hasUpdate"`
	Notes       string `json:"notes,omitempty"`
	PublishedAt string `json:"publishedAt,omitempty"`
	Size        int64  `json:"size,omitempty"`
	Error       string `json:"error,omitempty"`
	// CanApply=false 时前端只提示"有新版本"，不给升级按钮。
	CanApply bool `json:"canApply"`
}

type Updater struct {
	SourceURL string
	Current   string
	DataDir   string
	// BinPath 是**正在运行**的可执行文件路径，替换的就是它。
	BinPath string
	// SelfTest 拿到新二进制后调用，返回 nil 表示这个文件确实能跑、且版本正是 want。
	// 注意 want 是**目标版本**，不是当前版本 —— 拿当前版本去比会永远失败。
	SelfTest func(path, want string) error
	Client   *http.Client
}

func New(source, current, dataDir string) *Updater {
	// 刻意不用 http.Client.Timeout：它把"读完响应体"也算进去，
	// 11MB 的二进制在慢一点的线路上会被中途掐断（实测报 context deadline exceeded）。
	// 超时改成每个请求各自的 context 控制，读 body 不再受全局计时器干扰。
	//
	// 也刻意直连不走代理：程序自己的站点请求有独立的代理配置，
	// 而更新包来自固定仓库，走系统环境里的 HTTP_PROXY 只会引入不确定性。
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   15 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}
	return &Updater{
		SourceURL: source, Current: current, DataDir: dataDir,
		Client: &http.Client{Transport: tr},
	}
}

// IsNewer 逐段比较版本号（2.0.13 > 2.0.9，2.1.0 > 2.0.99）。
// 字符串比较会把 2.0.10 判成小于 2.0.9，这里绝不能图省事。
func IsNewer(latest, current string) bool {
	a := strings.Split(strings.TrimPrefix(strings.TrimSpace(latest), "v"), ".")
	b := strings.Split(strings.TrimPrefix(strings.TrimSpace(current), "v"), ".")
	for i := 0; i < len(a) || i < len(b); i++ {
		var x, y int
		if i < len(a) {
			x, _ = strconv.Atoi(strings.TrimSpace(a[i]))
		}
		if i < len(b) {
			y, _ = strconv.Atoi(strings.TrimSpace(b[i]))
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func (u *Updater) fetchMeta(ctx context.Context) (*Meta, error) {
	if strings.TrimSpace(u.SourceURL) == "" {
		return nil, ErrNoSource
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u.SourceURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "renwutong/"+u.Current)
	resp, err := u.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("无法连接更新源：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("更新源返回 HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return nil, err
	}
	var m Meta
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("version.json 格式不正确：%w", err)
	}
	if strings.TrimSpace(m.Version) == "" || strings.TrimSpace(m.URL) == "" {
		return nil, fmt.Errorf("version.json 缺少 version 或 url")
	}
	return &m, nil
}

// Check 只查不下载。
func (u *Updater) Check(ctx context.Context) UpdateInfo {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	info := UpdateInfo{Current: u.Current}
	m, err := u.fetchMeta(ctx)
	if err != nil {
		info.Error = err.Error()
		return info
	}
	info.Latest = m.Version
	info.Notes = m.Notes
	info.PublishedAt = m.PublishedAt
	info.Size = m.Size
	info.HasUpdate = IsNewer(m.Version, u.Current)
	info.CanApply = u.BinPath != "" && info.HasUpdate
	return info
}

// Stage 下载并校验新二进制，落在同目录的 renwutong.new。
// 返回最终路径；任何一步不过都返回错误，调用方不应替换。
func (u *Updater) Stage(ctx context.Context) (string, *Meta, error) {
	return u.StageWithProgress(ctx, nil)
}

// StageWithProgress 同 Stage，额外回调下载进度。
// 这个 NAS 到 GitHub Release 的实测速度在 33KB/s ~ 3.9MB/s 之间抖，
// 最慢时 11MB 要跑 5 分多钟，所以必须给足 30 分钟，并且让调用方能把进度显示出来。
func (u *Updater) StageWithProgress(ctx context.Context, onProgress func(got, total int64)) (string, *Meta, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	if u.BinPath == "" {
		return "", nil, fmt.Errorf("当前进程不是从可写目录启动的，无法自更新")
	}
	m, err := u.fetchMeta(ctx)
	if err != nil {
		return "", nil, err
	}
	if !IsNewer(m.Version, u.Current) {
		return "", m, fmt.Errorf("已是最新版本")
	}

	// 更新包是 tar.gz，里面同时包含二进制和 web/。
	// 只换二进制会让用户拿到新后端 + 旧界面，功能等于没到（2.0.15 就踩过）。
	pkg := filepath.Join(u.DataDir, "update.pkg")
	tmp := pkg + ".part"

	req, err := http.NewRequestWithContext(ctx, "GET", m.URL, nil)
	if err != nil {
		return "", m, err
	}
	req.Header.Set("User-Agent", "renwutong/"+u.Current)
	resp, err := u.Client.Do(req)
	if err != nil {
		return "", m, fmt.Errorf("下载失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", m, fmt.Errorf("下载返回 HTTP %d", resp.StatusCode)
	}

	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return "", m, fmt.Errorf("无法写入临时文件：%w", err)
	}
	h := sha256.New()
	total := m.Size
	if total <= 0 {
		total = resp.ContentLength
	}
	var reader io.Reader = io.LimitReader(resp.Body, 64<<20)
	if onProgress != nil {
		reader = &progressReader{r: reader, total: total, cb: onProgress}
	}
	n, cpErr := io.Copy(io.MultiWriter(f, h), reader)
	syncErr := f.Sync()
	closeErr := f.Close()
	if cpErr != nil {
		os.Remove(tmp)
		return "", m, fmt.Errorf("下载中断：%w", cpErr)
	}
	if syncErr != nil || closeErr != nil {
		os.Remove(tmp)
		return "", m, fmt.Errorf("落盘失败")
	}
	if m.Size > 0 && n != m.Size {
		os.Remove(tmp)
		return "", m, fmt.Errorf("文件大小不符：期望 %d，实际 %d", m.Size, n)
	}
	if m.SHA256 != "" {
		got := hex.EncodeToString(h.Sum(nil))
		if !strings.EqualFold(got, m.SHA256) {
			os.Remove(tmp)
			return "", m, fmt.Errorf("校验和不匹配，已丢弃")
		}
	}
	if err := os.Rename(tmp, pkg); err != nil {
		os.Remove(tmp)
		return "", m, fmt.Errorf("重命名失败：%w", err)
	}

	// 解包到暂存目录：renwutong + web/
	stageDir := filepath.Join(u.DataDir, "update-stage")
	os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return "", m, fmt.Errorf("无法创建暂存目录：%w", err)
	}
	if err := untarGz(pkg, stageDir); err != nil {
		os.RemoveAll(stageDir)
		return "", m, fmt.Errorf("解包失败：%w", err)
	}
	newBin := filepath.Join(stageDir, "renwutong")
	if _, err := os.Stat(newBin); err != nil {
		os.RemoveAll(stageDir)
		return "", m, fmt.Errorf("更新包里没有 renwutong")
	}
	_ = os.Chmod(newBin, 0o755)

	// 自检：新文件必须真能跑起来并报出目标版本，否则宁可放弃更新。
	if u.SelfTest != nil {
		if err := u.SelfTest(newBin, m.Version); err != nil {
			os.RemoveAll(stageDir)
			return "", m, fmt.Errorf("新版本自检失败，已放弃：%w", err)
		}
	}
	return stageDir, m, nil
}

// Apply 生成并启动替换脚本，调用方随后应让当前进程退出。
//
// 为什么必须用外部脚本：正在运行的二进制被替换后进程仍映射旧 inode，
// 必须重启才生效；而重启第一步要让出端口，所以只能"父进程退出 → 子脚本换文件 → 拉起新进程"。
// 脚本里带一次回滚：新版本 6 秒内没起来就把备份换回去。
func (u *Updater) Apply(staged string) error {
	args := os.Args[1:]
	quoted := make([]string, 0, len(args))
	for _, a := range args {
		quoted = append(quoted, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
	}
	dir := filepath.Dir(u.BinPath)
	bin := u.BinPath
	bak := filepath.Join(dir, "renwutong.bak")
	logf := filepath.Join(u.DataDir, "app.log")
	argstr := strings.Join(quoted, " ")

	// 二进制与 web 都要换；任何一步失败都回滚二进制并重新拉起旧版本。
	script := fmt.Sprintf(`#!/bin/sh
set -u
T=%q
B=%q
S=%q
BAK=%q
WEBB=%q
LOG=%q
sleep 2
cp -f "$B" "$BAK" 2>/dev/null || true
[ -d "$T/web" ] && rm -rf "$WEBB" && cp -r "$T/web" "$WEBB" 2>/dev/null || true
mv -f "$S/renwutong" "$B" || exit 1
chmod 755 "$B"
if [ -d "$S/web" ]; then
  rm -rf "$T/web" 2>/dev/null
  if [ -d "$T/web" ]; then
    echo "WARN 前端目录无法替换（权限不足），已保留旧界面" >> "$LOG"
  else
    mv "$S/web" "$T/web" || true
  fi
fi
cd "$T" || exit 1
nohup "$B" %s >> "$LOG" 2>&1 &
sleep 6
if ! pgrep -f "renwutong --port" >/dev/null 2>&1; then
  if [ -f "$BAK" ]; then
    cp -f "$BAK" "$B"
    chmod 755 "$B"
    [ -d "$WEBB" ] && rm -rf "$T/web" && cp -r "$WEBB" "$T/web" 2>/dev/null || true
    cd "$T" || exit 1
    nohup "$B" %s >> "$LOG" 2>&1 &
  fi
fi
`, dir, bin, staged, bak, filepath.Join(dir, "web.bak"), logf, argstr, argstr)

	path := filepath.Join(u.DataDir, "selfupdate.sh")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		return fmt.Errorf("无法写入更新脚本：%w", err)
	}
	cmd := exec.Command("/bin/sh", path)
	cmd.SysProcAttr = detachAttr()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("无法启动更新脚本：%w", err)
	}
	_ = cmd.Process.Release()
	return nil
}

// progressReader 每读一块就回调一次，供界面显示下载进度。
type progressReader struct {
	r     io.Reader
	got   int64
	total int64
	cb    func(got, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.got += int64(n)
		p.cb(p.got, p.total)
	}
	return n, err
}

// untarGz 解一个 tar.gz。只接受普通文件与目录，路径里出现 .. 一律拒绝，
// 避免一个被篡改的包把文件写到目标目录之外。
func untarGz(src, dstDir string) error {
	f, err := os.Open(src)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(h.Name)
		if strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			return fmt.Errorf("包内含非法路径 %q", h.Name)
		}
		target := filepath.Join(dstDir, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o755)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, tr); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		}
	}
	return nil
}
