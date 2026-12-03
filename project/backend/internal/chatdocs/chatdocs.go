// Package chatdocs locates the console's help document at run time.
//
// The document is one file, project/web/src/pages/help/help.md (help.en.md for
// the English console). The Help page renders it, the web build emits it next
// to the bundle, and the built-in assistant reads that emitted file on every
// turn. Nothing is baked into this binary: editing the document and rebuilding
// the frontend — or editing webdist/help.md on an installed server — changes
// what the assistant answers with from the next turn on, with no backend build.
package chatdocs

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	// envDoc and envDocEn point at the document explicitly; tests and unusual
	// layouts use them.
	envDoc   = "HAPIY_HELP_DOC"
	envDocEn = "HAPIY_HELP_DOC_EN"
	// zhName is the document every console falls back to; the English one
	// replaces it for an English console when it is there.
	zhName = "help.md"
	enName = "help.en.md"
	// maxDocBytes caps a read so a runaway file cannot be pasted into a prompt.
	maxDocBytes = 512 << 10
)

var warnOnce sync.Once

// Text returns the help document for a console language ("en" or "en-US" gets
// the English document when one is there, anything else the Chinese one).
// Empty means no document was found, and the caller leaves it out of the prompt.
func Text(lang string) string {
	english := strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "en")
	names := []string{zhName}
	if english {
		if text := readDoc(strings.TrimSpace(os.Getenv(envDocEn))); text != "" {
			return text
		}
		names = []string{enName, zhName}
	}
	if text := readDoc(strings.TrimSpace(os.Getenv(envDoc))); text != "" {
		return text
	}
	for _, dir := range docDirs() {
		for _, name := range names {
			if text := readDoc(filepath.Join(dir, name)); text != "" {
				return text
			}
		}
	}
	warnOnce.Do(func() {
		log.Printf("chatdocs: 内置助手的帮助文档没找到，本轮起不再附带文档；查找目录：%s", strings.Join(docDirs(), ", "))
	})
	return ""
}

// docDirs lists where the document can live, most specific first: the deployed
// web bundle an installed server runs (HAPIY_WEB_DIST, set by the launcher),
// then the checkout the binary was built from (a dev run), then the working
// directory of whoever started the process.
func docDirs() []string {
	dirs := make([]string, 0, 4)
	if dir := strings.TrimSpace(os.Getenv("HAPIY_WEB_DIST")); dir != "" {
		dirs = append(dirs, dir)
	}
	if exe, err := os.Executable(); err == nil {
		// <repo>/project/backend/hapiy -> <repo>/project/web/src/pages/help
		dirs = append(dirs, filepath.Join(filepath.Dir(exe), "..", "web", "src", "pages", "help"))
	}
	if cwd, err := os.Getwd(); err == nil {
		dirs = append(dirs,
			filepath.Join(cwd, "web", "src", "pages", "help"),
			filepath.Join(cwd, "project", "web", "src", "pages", "help"),
		)
	}
	return dirs
}

func readDoc(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || info.Size() == 0 || info.Size() > maxDocBytes {
		return ""
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}
