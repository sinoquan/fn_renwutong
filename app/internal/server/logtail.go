package server

// 实时运行日志 tail（P0.2）：fnOS 把容器 stdout 重定向到数据目录 app.log，
// 形如 "2026/12/04 22:07:47 INFO 站点巡检完成 checked=242 dead=17"。
// 前端「实时日志」页轮询本接口拿最近 n 行，原样展示、着色由前端做。
//
// 读法：从文件尾向前最多读 1MB（不全量加载，日志再大也不怕），
// 取最后 n 行按文件顺序（时间正序）返回。文件不存在是正常态
// （本地 Windows 开发环境没有这个文件），返回 missing=true 而不是报错。

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
)

// tail 契约参数与读取上限：默认 300 行、上限 1000 行、最多读文件尾 1MB。
const (
	logTailDefaultN = 300
	logTailMaxN     = 1000
	logTailMaxBytes = 1 << 20 // 1MB
	logTailFile     = "app.log"
)

// handleLogsTail GET /api/logs/tail?n=300 → {"lines": [...], "missing": false}。
// lines 按文件顺序（时间正序）原样返回，不做任何解析。
func (s *Server) handleLogsTail(w http.ResponseWriter, r *http.Request) {
	n := logTailDefaultN
	if v := r.URL.Query().Get("n"); v != "" {
		if p, err := strconv.Atoi(v); err == nil && p > 0 {
			n = p
		}
	}
	if n > logTailMaxN {
		n = logTailMaxN
	}
	lines, missing, err := tailFileLines(filepath.Join(s.dataDir, logTailFile), n)
	if err != nil {
		fail(w, 500, "读取日志失败："+err.Error())
		return
	}
	if lines == nil {
		lines = []string{}
	}
	writeJSON(w, 200, map[string]any{"lines": lines, "missing": missing})
}

// tailFileLines 读 path 的最后 n 行（按文件顺序返回）。
// missing=true 表示文件不存在（或路径被占用成目录）——调用方按「还没有日志」展示，
// 不是错误。
func tailFileLines(path string, n int) ([]string, bool, error) {
	fi, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, true, nil
		}
		return nil, false, err
	}
	if fi.IsDir() {
		// 路径被占用成目录是配置异常，按「没有日志文件」处理，不让页面崩。
		return []string{}, true, nil
	}
	if fi.Size() == 0 {
		return []string{}, false, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()

	// 只读文件尾 1MB：ReadAt 一次取完，更早的行不要。
	readLen := fi.Size()
	if readLen > logTailMaxBytes {
		readLen = logTailMaxBytes
	}
	buf := make([]byte, readLen)
	if _, err := f.ReadAt(buf, fi.Size()-readLen); err != nil && err != io.EOF {
		return nil, false, err
	}
	lines := splitTailLines(buf, fi.Size() > readLen)
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines, false, nil
}

// splitTailLines 把缓冲区拆成行（保序；容忍 \r\n 与结尾无换行的半行）。
//
// truncated=true 表示缓冲区不是从文件头开始：第一段要么是一行被截断的后半截，
// 要么恰好是上一行的换行符（该行开头不在缓冲区里），两种情况都应丢弃。
func splitTailLines(buf []byte, truncated bool) []string {
	var lines []string
	start := 0
	for i := 0; i < len(buf); i++ {
		if buf[i] == '\n' {
			line := bytes.TrimSuffix(buf[start:i], []byte("\r"))
			lines = append(lines, string(line))
			start = i + 1
		}
	}
	if start < len(buf) {
		// 结尾没有换行：正在写的那一行也返回（下一次轮询会拿到完整行）。
		line := bytes.TrimSuffix(buf[start:], []byte("\r"))
		lines = append(lines, string(line))
	}
	if truncated && len(lines) > 0 {
		lines = lines[1:]
	}
	return lines
}
