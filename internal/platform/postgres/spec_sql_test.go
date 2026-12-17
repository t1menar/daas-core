package postgres_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStripTransactionWrappers(t *testing.T) {
	in := "BEGIN;\r\nSELECT 1;\nCOMMIT;\nBEGIN\n  RETURN NEW;\nEND;\n"
	got := stripTxn(in)
	want := "SELECT 1;\nBEGIN\n  RETURN NEW;\nEND;\n"
	if got != want {
		t.Fatalf("снятие обёртки: %q", got)
	}
}

func TestMigrateSQLMatchesSpec(t *testing.T) {
	root := moduleRoot(t)
	specDDL := loadSpecDDL(t, root)
	want := []byte(stripTxn(specDDL))
	got, err := os.ReadFile(filepath.Join(root, "migrations", "000001_init.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Fatalf("000001_init.up.sql не совпал с docs/data/postgres-ddl.sql без строк BEGIN; и COMMIT;\n%s", firstMismatch(want, got))
	}
}

func stripTxn(sql string) string {
	var b strings.Builder
	for _, line := range strings.SplitAfter(sql, "\n") {
		if strings.TrimRight(line, "\r\n") == "BEGIN;" || strings.TrimRight(line, "\r\n") == "COMMIT;" {
			continue
		}
		b.WriteString(line)
	}
	return b.String()
}

func firstMismatch(want, got []byte) string {
	w := strings.Split(string(want), "\n")
	g := strings.Split(string(got), "\n")
	n := len(w)
	if len(g) > n {
		n = len(g)
	}
	for i := 0; i < n; i++ {
		var left, right string
		if i < len(w) {
			left = w[i]
		}
		if i < len(g) {
			right = g[i]
		}
		if left != right {
			return sprintfMismatch(i+1, left, right)
		}
	}
	return sprintfLen(len(want), len(got))
}

func sprintfMismatch(line int, left, right string) string {
	return strings.Join([]string{
		"строка " + itoa(line),
		"спека: " + quote(left),
		"миграция: " + quote(right),
	}, "\n")
}

func sprintfLen(want, got int) string {
	return "длины " + itoa(want) + " и " + itoa(got)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

func quote(s string) string {
	return `"` + s + `"`
}

func loadSpecDDL(t *testing.T, root string) string {
	t.Helper()
	repo, tag, sha := parseSpecLock(t, filepath.Join(root, "spec.lock"))
	wantCommit := resolveSpecCommit(t, repo, tag, sha)
	specDir := filepath.Join(root, "spec")
	ddlPath := filepath.Join(specDir, "docs", "data", "postgres-ddl.sql")
	openapiPath := filepath.Join(specDir, "docs", "contracts", "openapi", "daas-core.yaml")
	if _, err := os.Stat(ddlPath); err != nil || !fileExists(openapiPath) {
		specDir = cloneSpec(t, repo, tag, sha)
		ddlPath = filepath.Join(specDir, "docs", "data", "postgres-ddl.sql")
	}
	gotCommit := gitRevParse(t, specDir)
	if gotCommit != wantCommit {
		t.Fatalf("каталог спеки (%s) не совпадает с spec.lock (%s)", gotCommit, wantCommit)
	}
	body, err := os.ReadFile(ddlPath)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func parseSpecLock(t *testing.T, path string) (repo, tag, sha string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seenRepo, seenTag, seenSHA := 0, 0, 0
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "repo="):
			seenRepo++
			repo = strings.TrimPrefix(line, "repo=")
		case strings.HasPrefix(line, "tag="):
			seenTag++
			tag = strings.TrimPrefix(line, "tag=")
		case strings.HasPrefix(line, "sha="):
			seenSHA++
			sha = strings.TrimPrefix(line, "sha=")
		default:
			t.Fatalf("spec.lock: неизвестная строка %q", line)
		}
	}
	if seenRepo != 1 || repo == "" || !strings.HasPrefix(repo, "https://github.com/") {
		t.Fatal("spec.lock: нужна одна строка repo=https://github.com/...")
	}
	if seenTag > 1 || seenSHA > 1 || (seenTag == 1 && seenSHA == 1) || (seenTag == 0 && seenSHA == 0) {
		t.Fatal("spec.lock: допустим только tag= или только sha=")
	}
	if seenTag == 1 && tag == "" {
		t.Fatal("spec.lock: пустой tag=")
	}
	if seenSHA == 1 && len(sha) < 40 {
		t.Fatal("spec.lock: sha= должен быть полным")
	}
	return repo, tag, sha
}

func resolveSpecCommit(t *testing.T, repo, tag, sha string) string {
	t.Helper()
	if sha != "" {
		return sha
	}
	if commit := lsRemote(t, repo, "refs/tags/"+tag+"^{}"); commit != "" {
		return commit
	}
	if commit := lsRemote(t, repo, "refs/tags/"+tag); commit != "" {
		return commit
	}
	t.Fatalf("тег %s не найден в %s", tag, repo)
	return ""
}

func lsRemote(t *testing.T, repo, ref string) string {
	t.Helper()
	cmd := exec.Command("git", "ls-remote", repo, ref)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git ls-remote %s: %v", ref, err)
	}
	fields := strings.Fields(string(out))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func cloneSpec(t *testing.T, repo, tag, sha string) string {
	t.Helper()
	dir := t.TempDir()
	if tag != "" {
		cmd := exec.Command("git", "-c", "advice.detachedHead=false", "clone", "--quiet", "--depth", "1", "--branch", tag, repo, dir)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("clone %s: %v %s", tag, err, out)
		}
		return dir
	}
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "remote", "add", "origin", repo)
	runGit(t, dir, "fetch", "--depth", "1", "origin", sha)
	runGit(t, dir, "-c", "advice.detachedHead=false", "checkout", "--detach", "--quiet", "FETCH_HEAD")
	return dir
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v %s", strings.Join(args, " "), err, out)
	}
}

func gitRevParse(t *testing.T, dir string) string {
	t.Helper()
	cmd := exec.Command("git", "-C", dir, "rev-parse", "HEAD")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	return strings.TrimSpace(string(out))
}
