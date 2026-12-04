package selfupdate

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// 桌面外壳（macOS 的 hapiy.app、Windows 的 hapiy 目录）随发行包一起发布，但它
// 不在核心二进制旁边：原地升级默认只换 hapiy + webdist。这里用同一份资产把已装
// 的桌面外壳也换掉，让「网页内升级」和 `hapiy upgrade` 一次把整个发行版带上。
//
// 只替换"原生外壳"：
//   - macOS：bundle 的主可执行文件是编译出来的 Mach-O（Swift + WKWebView）。
//     老发行包或没装原生壳的机器上，桌面上的 hapiy.app 是 install.sh 生成的
//     Chrome 启动器（一个 /bin/sh 脚本），那属于 PWA 路径，一律不动。
//   - Windows：<state>\app\hapiy 里带 WebView2 DLL 的外壳目录；PWA 兜底安装
//     只有 .vbs + .lnk，没有这个目录。
//
// 外壳替换是尽力而为的：失败只记一行日志，不回滚已经换好的核心二进制。
// shellAppName 是发行包里的外壳名字，也是安装器装出来的名字（APP_NAME）。
const shellAppName = "hapiy"

// windowsShellFiles 是 Windows 外壳必须齐备的文件；缺一个就说明那里不是外壳。
var windowsShellFiles = []string{
	"hapiy.exe",
	"Microsoft.Web.WebView2.Core.dll",
	"Microsoft.Web.WebView2.WinForms.dll",
	"WebView2Loader.dll",
}

// upgradeDesktopShell 在解压目录里找到新外壳就替换已装的旧外壳。
// 返回是否真的替换了（没装外壳 / 装的是 PWA 启动器时返回 false）。
func upgradeDesktopShell(stageDir string) (bool, error) {
	switch runtime.GOOS {
	case "darwin":
		src := filepath.Join(stageDir, shellAppName+".app")
		if !dirExists(src) {
			return false, nil
		}
		dst := macShellTarget()
		if dst == "" {
			return false, nil
		}
		if err := replaceShellDir(src, dst); err != nil {
			return false, err
		}
		signMacApp(dst)
		return true, nil
	case "windows":
		src := filepath.Join(stageDir, shellAppName)
		if !isWindowsShellDir(src) {
			return false, nil
		}
		dst := windowsShellDir()
		if dst == "" || !isWindowsShellDir(dst) {
			return false, nil
		}
		if err := replaceShellDir(src, dst); err != nil {
			return false, err
		}
		return true, nil
	}
	return false, nil
}

// macShellTarget 按 install.sh 的落点找已装的原生外壳：桌面优先（安装器固定
// 装这里），用户自己拖去 Applications 的情况也认。返回空串表示没有原生外壳。
func macShellTarget() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	candidates := []string{
		filepath.Join(home, "Desktop", shellAppName+".app"),
		filepath.Join(home, "Applications", shellAppName+".app"),
		filepath.Join("/Applications", shellAppName+".app"),
	}
	for _, app := range candidates {
		if isNativeMacShell(app) {
			return app
		}
	}
	return ""
}

// machOMagic 是 Mach-O 文件头的四种字节序组合（含 universal/fat）。
var machOMagic = [][4]byte{
	{0xcf, 0xfa, 0xed, 0xfe}, // 64 位小端
	{0xce, 0xfa, 0xed, 0xfe}, // 32 位小端
	{0xfe, 0xed, 0xfa, 0xcf}, // 64 位大端
	{0xfe, 0xed, 0xfa, 0xce}, // 32 位大端
	{0xca, 0xfe, 0xba, 0xbe}, // universal / fat
	{0xca, 0xfe, 0xba, 0xbf}, // fat 64
}

// isNativeMacShell 判断 bundle 是不是原生外壳：主可执行文件是 Mach-O。
// install.sh 生成的 Chrome 启动器是 /bin/sh 脚本，开头是 "#!"。
func isNativeMacShell(app string) bool {
	f, err := os.Open(macShellExecutable(app))
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return false
	}
	for _, candidate := range machOMagic {
		if magic == candidate {
			return true
		}
	}
	return false
}

// macShellExecutable 取 bundle 的主可执行文件：优先 Info.plist 里的
// CFBundleExecutable，读不到就按包名猜。
func macShellExecutable(app string) string {
	name := shellAppName
	if raw, err := os.ReadFile(filepath.Join(app, "Contents", "Info.plist")); err == nil {
		if v := plistStringValue(raw, "CFBundleExecutable"); v != "" {
			name = v
		}
	}
	return filepath.Join(app, "Contents", "MacOS", name)
}

var plistKeyRe = regexp.MustCompile(`<key>([^<]+)</key>`)

// plistStringValue 从 XML plist 里取一个 <string> 值（结构简单，够用即可）。
func plistStringValue(raw []byte, key string) string {
	text := string(raw)
	for _, loc := range plistKeyRe.FindAllStringSubmatchIndex(text, -1) {
		if text[loc[2]:loc[3]] != key {
			continue
		}
		rest := text[loc[1]:]
		open := strings.Index(rest, "<string>")
		if open < 0 {
			return ""
		}
		rest = rest[open+len("<string>"):]
		end := strings.Index(rest, "</string>")
		if end < 0 {
			return ""
		}
		return strings.TrimSpace(rest[:end])
	}
	return ""
}

// windowsShellDir 是 install.ps1 装外壳的位置：<HAPIY_HOME|%USERPROFILE%\.hapiy>\app\hapiy。
func windowsShellDir() string {
	root := os.Getenv("HAPIY_HOME")
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return ""
		}
		root = filepath.Join(home, ".hapiy")
	}
	return filepath.Join(root, "app", shellAppName)
}

// isWindowsShellDir 用安装器同样的必备文件清单判断目录里是不是外壳。
func isWindowsShellDir(dir string) bool {
	if dir == "" {
		return false
	}
	for _, name := range windowsShellFiles {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.IsDir() || info.Size() == 0 {
			return false
		}
	}
	return true
}

// replaceShellDir 用 src 覆盖 dst：先复制到 dst 同目录的暂存点（保证 rename 同
// 文件系统），再把旧目录挪开、新目录换上。旧目录删不掉（Windows 上外壳还在跑时
// 会这样）不算失败，留着下次升级再清。
func replaceShellDir(src, dst string) error {
	parent := filepath.Dir(dst)
	base := filepath.Base(dst)
	stage := filepath.Join(parent, "."+base+".hapiy-new")
	backup := filepath.Join(parent, "."+base+".hapiy-old")

	_ = os.RemoveAll(stage)
	if err := copyTree(src, stage); err != nil {
		_ = os.RemoveAll(stage)
		return fmt.Errorf("selfupdate: stage desktop shell: %w", err)
	}
	_ = os.RemoveAll(backup)
	if dirExists(dst) {
		if err := os.Rename(dst, backup); err != nil {
			_ = os.RemoveAll(stage)
			return fmt.Errorf("selfupdate: set aside old desktop shell: %w", err)
		}
	}
	if err := os.Rename(stage, dst); err != nil {
		_ = os.Rename(backup, dst)
		_ = os.RemoveAll(stage)
		return fmt.Errorf("selfupdate: replace desktop shell: %w", err)
	}
	_ = os.RemoveAll(backup)
	return nil
}

// copyTree 递归复制目录，保留文件的权限位（外壳里的可执行位不能丢）。
func copyTree(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", src)
	}
	return filepath.WalkDir(src, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			// 外壳里没有软链接/设备文件；遇到就跳过，别把它当普通文件拷。
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		return copyFile(path, target, info.Mode().Perm())
	})
}

func copyFile(src, dst string, perm os.FileMode) error {
	in, err := os.Open(src) // #nosec G304 -- 本进程下载的发行包解压目录
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, perm|0o200) // #nosec G304
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// signMacApp 和 install.sh 一样去掉隔离属性并 ad-hoc 重签一次（失败无妨）：
// 不动签名的话，替换后的 bundle 在部分机器上会被 Gatekeeper 拦。
func signMacApp(app string) {
	if path, err := exec.LookPath("xattr"); err == nil {
		cmd := exec.Command(path, "-dr", "com.apple.quarantine", app)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		_ = cmd.Run()
	}
	if path, err := exec.LookPath("codesign"); err == nil {
		cmd := exec.Command(path, "--force", "-s", "-", app)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		_ = cmd.Run()
	}
}
