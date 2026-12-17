package kura

import (
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// gitTest skips without git and returns a Kura plus a git runner with a fixed identity.
func gitTest(t *testing.T) (*Kura, func(dir string, args ...string) string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	k := &Kura{cfg: &Config{}, log: slog.New(slog.DiscardHandler)}
	identity := []string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}
	return k, func(dir string, args ...string) string {
		t.Helper()
		out, err := k.git(t.Context(), Repo{}, dir, append(identity, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
}

func TestFlattenLatestHistory(t *testing.T) {
	k, run := gitTest(t)
	ctx := t.Context()
	tmp := t.TempDir()

	src := filepath.Join(tmp, "src")
	run("", "init", "--quiet", "-b", "main", src)
	for _, c := range []string{"one", "two", "three"} {
		run(src, "commit", "--quiet", "--allow-empty", "-m", c)
	}
	run(src, "tag", "-a", "-m", "release", "v1", "HEAD~1")
	run(src, "checkout", "--quiet", "-b", "dev")
	run(src, "commit", "--quiet", "--allow-empty", "-m", "four")
	run(src, "checkout", "--quiet", "main")

	shallow := filepath.Join(tmp, "shallow.git")
	run("", "init", "--bare", "--quiet", shallow)
	run(shallow, "fetch", "--quiet", "--no-tags", "--depth", "1", "file://"+src, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
	run(shallow, "symbolic-ref", "HEAD", "refs/heads/main")

	flat := filepath.Join(tmp, "flat.git")
	if err := k.flatten(ctx, shallow, flat, "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(tmp, "repo.bundle")
	run(flat, "bundle", "create", "--quiet", bundle, "--all")

	restored := filepath.Join(tmp, "restored.git")
	run("", "clone", "--quiet", "--mirror", bundle, restored)
	run(restored, "fsck", "--no-progress")

	if got := run(restored, "rev-list", "--all", "--count"); got != "3" {
		t.Fatalf("expected one commit per tip (main, dev, v1), got %s", got)
	}
	if got := run(restored, "rev-list", "--all", "--parents", "--no-walk"); strings.Contains(got, " ") {
		t.Fatalf("tips must have no parents:\n%s", got)
	}
	for _, ref := range []string{"main", "dev", "v1"} {
		if want, got := run(src, "log", "-1", "--format=%s %an %ad", ref), run(restored, "log", "-1", "--format=%s %an %ad", ref); want != got {
			t.Fatalf("%s: message, author or date changed: %q != %q", ref, got, want)
		}
	}
	if got := run(restored, "cat-file", "-t", "v1"); got != "tag" {
		t.Fatalf("annotated tag became %s", got)
	}
	if got := run(restored, "symbolic-ref", "HEAD"); got != "refs/heads/main" {
		t.Fatalf("HEAD = %s", got)
	}
}

func TestLoadConfigHistory(t *testing.T) {
	t.Setenv("KURA_S3_BUCKET", "b")
	t.Setenv("KURA_REPOS", "https://example.com/a.git")
	for value, ok := range map[string]bool{"": true, "full": true, "Latest": true, "shallow": false} {
		t.Setenv("KURA_HISTORY", value)
		c, err := LoadConfig()
		if (err == nil) != ok {
			t.Fatalf("KURA_HISTORY=%q: err = %v", value, err)
		}
		if ok && value == "" && c.History != HistoryFull {
			t.Fatalf("default history = %q", c.History)
		}
	}
}
