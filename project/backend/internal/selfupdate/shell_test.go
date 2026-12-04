package selfupdate

import (
	"os"
	"path/filepath"
	"testing"
)

// writeFile 建目录并写文件，附带权限位。
func writeFile(t *testing.T, path string, perm os.FileMode, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(path, content, perm); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// machO 是 64 位 Mach-O 的文件头（原生外壳的主可执行文件长这样）。
var machO = []byte{0xcf, 0xfa, 0xed, 0xfe, 0x07, 0x00, 0x00, 0x01}

func TestIsNativeMacShell(t *testing.T) {
	root := t.TempDir()
	native := filepath.Join(root, "hapiy.app")
	writeFile(t, filepath.Join(native, "Contents", "Info.plist"), 0o644,
		[]byte(`<?xml version="1.0"?><plist><dict><key>CFBundleExecutable</key><string>hapiy</string></dict></plist>`))
	writeFile(t, filepath.Join(native, "Contents", "MacOS", "hapiy"), 0o755, machO)
	if !isNativeMacShell(native) {
		t.Fatal("native shell not detected")
	}

	launcher := filepath.Join(root, "launcher.app")
	writeFile(t, filepath.Join(launcher, "Contents", "Info.plist"), 0o644,
		[]byte(`<?xml version="1.0"?><plist><dict><key>CFBundleIdentifier</key><string>dev.hapiy.launcher</string><key>CFBundleExecutable</key><string>hapiy</string></dict></plist>`))
	writeFile(t, filepath.Join(launcher, "Contents", "MacOS", "hapiy"), 0o755, []byte("#!/bin/sh\nexec open http://127.0.0.1:8317\n"))
	if isNativeMacShell(launcher) {
		t.Fatal("chrome launcher must not count as a native shell")
	}
	if isNativeMacShell(filepath.Join(root, "missing.app")) {
		t.Fatal("missing bundle must not count as a native shell")
	}
}

func TestMacShellTargetPrefersNativeOverLauncher(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// 桌面上是 Chrome 启动器：没有原生外壳时不能返回它。
	launcher := filepath.Join(home, "Desktop", "hapiy.app")
	writeFile(t, filepath.Join(launcher, "Contents", "MacOS", "hapiy"), 0o755, []byte("#!/bin/sh\n"))
	if got := macShellTarget(); got != "" {
		t.Fatalf("launcher must not be a target, got %q", got)
	}

	// 换成原生外壳就能找到。
	writeFile(t, filepath.Join(launcher, "Contents", "MacOS", "hapiy"), 0o755, machO)
	if got := macShellTarget(); got != launcher {
		t.Fatalf("want %q, got %q", launcher, got)
	}
}

func TestPlistStringValue(t *testing.T) {
	raw := []byte(`<plist><dict><key>CFBundleExecutable</key><string> hapiy </string><key>Other</key><string>x</string></dict></plist>`)
	if got := plistStringValue(raw, "CFBundleExecutable"); got != "hapiy" {
		t.Fatalf("want hapiy, got %q", got)
	}
	if got := plistStringValue(raw, "Missing"); got != "" {
		t.Fatalf("want empty, got %q", got)
	}
}

func TestIsWindowsShellDir(t *testing.T) {
	dir := t.TempDir()
	for _, name := range windowsShellFiles[:len(windowsShellFiles)-1] {
		writeFile(t, filepath.Join(dir, name), 0o644, []byte("x"))
	}
	if isWindowsShellDir(dir) {
		t.Fatal("incomplete shell dir must not count")
	}
	writeFile(t, filepath.Join(dir, windowsShellFiles[len(windowsShellFiles)-1]), 0o644, []byte("x"))
	if !isWindowsShellDir(dir) {
		t.Fatal("complete shell dir must count")
	}
	// 空文件（安装器认为缺失）不算齐备。
	writeFile(t, filepath.Join(dir, windowsShellFiles[0]), 0o644, nil)
	if isWindowsShellDir(dir) {
		t.Fatal("zero-length shell file must not count")
	}
}

func TestWindowsShellDirPath(t *testing.T) {
	t.Setenv("HAPIY_HOME", filepath.Join("tmp", "state"))
	want := filepath.Join("tmp", "state", "app", "hapiy")
	if got := windowsShellDir(); got != want {
		t.Fatalf("want %q, got %q", want, got)
	}
}

func TestReplaceShellDirSwapsAndKeepsModes(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "stage", "hapiy.app")
	writeFile(t, filepath.Join(src, "Contents", "MacOS", "hapiy"), 0o755, []byte("new"))
	writeFile(t, filepath.Join(src, "Contents", "Info.plist"), 0o644, []byte("new-plist"))

	dst := filepath.Join(root, "Desktop", "hapiy.app")
	writeFile(t, filepath.Join(dst, "Contents", "MacOS", "hapiy"), 0o755, []byte("old"))
	writeFile(t, filepath.Join(dst, "Contents", "stale.txt"), 0o644, []byte("stale"))

	if err := replaceShellDir(src, dst); err != nil {
		t.Fatalf("replaceShellDir: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dst, "Contents", "MacOS", "hapiy"))
	if err != nil {
		t.Fatalf("read replaced exec: %v", err)
	}
	if string(got) != "new" {
		t.Fatalf("want new content, got %q", got)
	}
	if _, err := os.Stat(filepath.Join(dst, "Contents", "stale.txt")); !os.IsNotExist(err) {
		t.Fatal("stale file from the old bundle must be gone")
	}
	info, err := os.Stat(filepath.Join(dst, "Contents", "MacOS", "hapiy"))
	if err != nil {
		t.Fatalf("stat replaced exec: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("exec bit lost: %v", info.Mode())
	}
	// 暂存点/备份目录都要清干净。
	entries, err := os.ReadDir(filepath.Dir(dst))
	if err != nil {
		t.Fatalf("read desktop dir: %v", err)
	}
	for _, entry := range entries {
		if entry.Name() != "hapiy.app" {
			t.Fatalf("leftover entry: %s", entry.Name())
		}
	}
}

func TestReplaceShellDirCreatesMissingTarget(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "stage", "hapiy")
	writeFile(t, filepath.Join(src, "hapiy.exe"), 0o644, []byte("shell"))
	dst := filepath.Join(root, "app", "hapiy")
	if err := replaceShellDir(src, dst); err != nil {
		t.Fatalf("replaceShellDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, "hapiy.exe")); err != nil {
		t.Fatalf("shell not installed: %v", err)
	}
}

func TestUpgradeDesktopShellSkipsWhenArchiveHasNoShell(t *testing.T) {
	stage := t.TempDir()
	replaced, err := upgradeDesktopShell(stage)
	if err != nil {
		t.Fatalf("upgradeDesktopShell: %v", err)
	}
	if replaced {
		t.Fatal("nothing to replace, must report false")
	}
}

func TestUpgradeDesktopShellReplacesNativeShellOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	stage := filepath.Join(t.TempDir(), "stage")
	writeFile(t, filepath.Join(stage, "hapiy.app", "Contents", "MacOS", "hapiy"), 0o755, machO)
	writeFile(t, filepath.Join(stage, "hapiy.app", "Contents", "Info.plist"), 0o644, []byte("<plist><dict><key>CFBundleExecutable</key><string>hapiy</string></dict></plist>"))

	// 没装外壳：什么都不做。
	if replaced, err := upgradeDesktopShell(stage); err != nil || replaced {
		t.Fatalf("no installed shell: replaced=%v err=%v", replaced, err)
	}

	// 装的是 Chrome 启动器（脚本）：也不能动。
	app := filepath.Join(home, "Desktop", "hapiy.app")
	writeFile(t, filepath.Join(app, "Contents", "MacOS", "hapiy"), 0o755, []byte("#!/bin/sh\nexec open http://127.0.0.1:8317\n"))
	if replaced, err := upgradeDesktopShell(stage); err != nil || replaced {
		t.Fatalf("launcher must be left alone: replaced=%v err=%v", replaced, err)
	}
	if raw, err := os.ReadFile(filepath.Join(app, "Contents", "MacOS", "hapiy")); err != nil || len(raw) == 0 || raw[0] != '#' {
		t.Fatalf("launcher was modified: %q err=%v", raw, err)
	}

	// 换回原生外壳（内容还是旧的 Mach-O）：这次要换成新壳。
	oldShell := append(append([]byte{}, machO...), []byte("old")...)
	writeFile(t, filepath.Join(app, "Contents", "MacOS", "hapiy"), 0o755, oldShell)
	if replaced, err := upgradeDesktopShell(stage); err != nil || !replaced {
		t.Fatalf("native shell must be replaced: replaced=%v err=%v", replaced, err)
	}
	raw, err := os.ReadFile(filepath.Join(app, "Contents", "MacOS", "hapiy"))
	if err != nil {
		t.Fatalf("read replaced shell: %v", err)
	}
	if string(raw) != string(machO) {
		t.Fatalf("shell content not replaced: %q", raw)
	}
	if _, err := os.Stat(filepath.Join(app, "Contents", "Info.plist")); err != nil {
		t.Fatalf("bundle contents missing after swap: %v", err)
	}
}
