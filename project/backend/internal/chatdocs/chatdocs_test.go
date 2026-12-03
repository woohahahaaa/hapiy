package chatdocs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The document is read from disk on every call: an edit made between two turns
// must show up in the second one, with no process restart and no rebuild.
func TestTextFollowsTheFileOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "help.md")
	t.Setenv(envDoc, path)
	t.Setenv(envDocEn, "")

	write(t, path, "# 第一版\n\n## 典型场景\n")
	if got := Text("zh"); !strings.Contains(got, "第一版") {
		t.Fatalf("first read = %q", got)
	}
	write(t, path, "# 第二版\n\n## 典型场景\n")
	if got := Text("zh"); !strings.Contains(got, "第二版") {
		t.Fatalf("an edit did not take effect: %q", got)
	}
}

func TestTextPicksTheConsoleLanguage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(envDoc, "")
	t.Setenv(envDocEn, "")
	write(t, filepath.Join(dir, zhName), "# hapiy帮助文档\n\n## 典型场景\n")
	write(t, filepath.Join(dir, enName), "# hapiy Help\n\n## Typical scenarios\n")
	t.Setenv("HAPIY_WEB_DIST", dir)

	if got := Text("zh"); !strings.Contains(got, "典型场景") {
		t.Fatalf("Chinese console got %q", got)
	}
	en := Text("en-US")
	if !strings.Contains(en, "Typical scenarios") || strings.Contains(en, "典型场景") {
		t.Fatalf("English console got %q", en)
	}
	// An explicit override wins over the deployed bundle.
	override := filepath.Join(dir, "override.md")
	write(t, override, "# override\n")
	t.Setenv(envDoc, override)
	if got := Text("zh"); got != "# override" {
		t.Fatalf("override ignored: %q", got)
	}
}

func TestTextFallsBackToChineseForEnglish(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(envDoc, "")
	t.Setenv(envDocEn, "")
	write(t, filepath.Join(dir, zhName), "# 只有中文\n")
	t.Setenv("HAPIY_WEB_DIST", dir)

	if got := Text("en"); !strings.Contains(got, "只有中文") {
		t.Fatalf("an English console without an English document should still get the Chinese one: %q", got)
	}
}

func TestTextIsEmptyWithoutADocument(t *testing.T) {
	t.Setenv(envDoc, "")
	t.Setenv(envDocEn, "")
	t.Setenv("HAPIY_WEB_DIST", t.TempDir())
	if got := Text("zh"); got != "" {
		t.Fatalf("expected no document, got %q", got)
	}
}

// An empty or oversized file is not a document: it must not reach a prompt.
func TestTextIgnoresEmptyAndOversizedFiles(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(envDoc, "")
	t.Setenv(envDocEn, "")
	t.Setenv("HAPIY_WEB_DIST", dir)
	write(t, filepath.Join(dir, zhName), "   \n")
	if got := Text("zh"); got != "" {
		t.Fatalf("an empty document must be ignored, got %q", got)
	}
	write(t, filepath.Join(dir, zhName), strings.Repeat("大", maxDocBytes))
	if got := Text("zh"); got != "" {
		t.Fatalf("an oversized document must be ignored, got %d runes", len([]rune(got)))
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
