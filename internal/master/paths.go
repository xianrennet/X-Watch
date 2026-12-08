package master

// 界面路径约定：Web 界面中所有涉及文件的输入框只显示「相对路径」，
// 基准目录为程序所在目录（ProgramDir），例如 x-watch.yaml、data/ip2region_v4.xdb。
// 后端在读写文件时再用 ResolveUIPath 把相对路径还原成绝对路径。
// 这样部署目录变化时界面显示稳定，也不会暴露服务器上的绝对目录结构。

import (
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// Windows 跨盘时 filepath.Rel 无法计算，用 ../D:/... 这类形式表达，
// 既保持「相对路径」外观，又能在 ResolveUIPath 中无损还原。
var winVolumeRel = regexp.MustCompile(`^\.\./([A-Za-z]:)/(.+)$`)

// UIPath 把路径转换成界面展示用的相对路径（统一使用正斜杠）。
//   - 已是相对路径：原样清理后返回；
//   - 程序目录内：相对程序目录，如 data/ip2region_v4.xdb；
//   - 程序目录外（同盘/同根）：以 ../ 开头，如 ../share/ip2region_v4.xdb；
//   - Windows 跨盘：以 ../D:/ 开头，如 ../D:/libs/ip2region_v4.xdb。
//
// 返回值一定不是绝对路径。
func UIPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if !filepath.IsAbs(p) {
		return filepath.ToSlash(filepath.Clean(p))
	}
	abs := filepath.Clean(p)
	if rel, err := filepath.Rel(ProgramDir(), abs); err == nil {
		return filepath.ToSlash(rel)
	}
	vol := filepath.VolumeName(abs)
	rest := strings.TrimLeft(strings.TrimPrefix(abs, vol), `\/`)
	letter := strings.TrimSuffix(vol, ":")
	if runtime.GOOS != "windows" || letter == "" {
		return filepath.ToSlash(filepath.Base(abs))
	}
	return "../" + letter + ":/" + filepath.ToSlash(rest)
}

// ResolveUIPath 把界面填写的路径还原为绝对路径（相对路径以程序目录为基准）。
// 同时兼容历史配置里保存的绝对路径以及 UIPath 生成的跨盘相对形式。
func ResolveUIPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	slashed := filepath.ToSlash(p)
	if m := winVolumeRel.FindStringSubmatch(slashed); m != nil && runtime.GOOS == "windows" {
		return filepath.Join(m[1]+string(filepath.Separator), filepath.FromSlash(m[2]))
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(ProgramDir(), filepath.FromSlash(p))
}
