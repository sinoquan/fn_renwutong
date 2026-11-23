package sites

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// PruneStaleDataRules 删掉数据目录里「不比程序包内更新」的规则副本。
//
// 为什么需要：data/rules 是规则在线同步落盘的地方，加载顺序在包内 rules/ 之后，
// 会覆盖包内同名规则。程序升级带了新规则时，只要数据目录里还留着旧副本，
// 用户看到的就一直是旧的 —— 而且没有任何报错，表现为"改了但没生效"。
//
// 只删「包内版本 >= 数据副本版本」的：数据副本更新（说明在线更新拿到了更晚的版本）
// 时保留，否则会把用户刚同步下来的新规则删掉。
func PruneStaleDataRules(dataDir string, pkgDirs []string) (int, error) {
	dataDirRules := filepath.Join(dataDir, "rules")
	entries, err := os.ReadDir(dataDirRules)
	if err != nil {
		return 0, nil // 目录不存在是常态
	}

	pkgVer := map[string]string{}
	for _, dir := range pkgDirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
				continue
			}
			id, ver := ruleHead(filepath.Join(dir, e.Name()))
			if id != "" {
				pkgVer[id] = ver // 后读的目录优先，与加载顺序一致
			}
		}
	}

	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
			continue
		}
		p := filepath.Join(dataDirRules, e.Name())
		id, ver := ruleHead(p)
		if id == "" {
			continue
		}
		pv, ok := pkgVer[id]
		if !ok {
			continue // 包里没有这条（纯在线新增），保留
		}
		if compareVer(pv, ver) >= 0 {
			if os.Remove(p) == nil {
				removed++
			}
		}
	}
	return removed, nil
}

// ruleHead 只解出 id 与 version，避免为判断版本而完整解析规则。
func ruleHead(path string) (string, string) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", ""
	}
	var head struct {
		ID      string `yaml:"id"`
		Version string `yaml:"version"`
	}
	if yaml.Unmarshal(b, &head) != nil {
		return "", ""
	}
	return head.ID, head.Version
}

// compareVer 比较 x.y.z 形式的版本；解析不了的一律当 0（宁可多留一份，也不误删）。
func compareVer(a, b string) int {
	pa, pb := parseVer(a), parseVer(b)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			if pa[i] > pb[i] {
				return 1
			}
			return -1
		}
	}
	return 0
}

func parseVer(s string) [3]int {
	var out [3]int
	for i, p := range strings.SplitN(strings.TrimSpace(s), ".", 3) {
		if i > 2 {
			break
		}
		n, _ := strconv.Atoi(strings.TrimSpace(p))
		out[i] = n
	}
	return out
}
