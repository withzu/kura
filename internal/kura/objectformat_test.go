package kura

import (
	"io"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestObjectFormat(t *testing.T) {
	sha1 := strings.Repeat("a", 40)
	sha256 := strings.Repeat("b", 64)
	for out, want := range map[string]string{
		"":                             "sha1",
		"ref: refs/heads/main\tHEAD\n": "sha1",
		sha1 + "\tHEAD\n" + sha1 + "\trefs/heads/main\n":                                      "sha1",
		"ref: refs/heads/main\tHEAD\n" + sha256 + "\tHEAD\n" + sha256 + "\trefs/heads/main\n": "sha256",
	} {
		if got := objectFormat([]byte(out)); got != want {
			t.Fatalf("objectFormat(%q) = %s, want %s", out, got, want)
		}
	}
}

// TestSHA256Repository runs the steps of a backup against a sha256 repository: the
// format is read from ls-remote, the bare clone is created in it, and the bundle
// restores. The flattened copy for KURA_HISTORY=latest keeps the format as well.
func TestSHA256Repository(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	k := &Kura{cfg: &Config{}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	ctx := t.Context()
	tmp := t.TempDir()
	run := func(dir string, args ...string) string {
		t.Helper()
		out, err := k.git(ctx, Repo{}, dir, append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}

	src := filepath.Join(tmp, "src")
	run("", "init", "--quiet", "--object-format=sha256", "-b", "main", src)
	run(src, "commit", "--quiet", "--allow-empty", "-m", "one")
	run(src, "commit", "--quiet", "--allow-empty", "-m", "two")
	url := "file://" + src

	format := objectFormat([]byte(run("", "ls-remote", "--symref", url)))
	if format != "sha256" {
		t.Fatalf("detected %s", format)
	}

	mirror := filepath.Join(tmp, "mirror.git")
	run("", "init", "--bare", "--quiet", "--object-format="+format, mirror)
	run(mirror, "fetch", "--quiet", "--no-tags", url, "+refs/heads/*:refs/heads/*")
	if got := k.repoFormat(ctx, mirror); got != "sha256" {
		t.Fatalf("mirror format = %q", got)
	}
	if got := k.repoFormat(ctx, filepath.Join(tmp, "missing.git")); got != "" {
		t.Fatalf("missing repository format = %q", got)
	}

	bundle := filepath.Join(tmp, "repo.bundle")
	run(mirror, "bundle", "create", "--quiet", bundle, "--all")
	restored := filepath.Join(tmp, "restored.git")
	run("", "clone", "--quiet", "--mirror", bundle, restored)
	run(restored, "fsck", "--no-progress")
	if want, got := run(src, "rev-parse", "main"), run(restored, "rev-parse", "main"); want != got {
		t.Fatalf("restored main = %s, want %s", got, want)
	}

	shallow := filepath.Join(tmp, "shallow.git")
	run("", "init", "--bare", "--quiet", "--object-format="+format, shallow)
	run(shallow, "fetch", "--quiet", "--no-tags", "--depth", "1", url, "+refs/heads/*:refs/heads/*")
	flat := filepath.Join(tmp, "flat.git")
	if err := k.flatten(ctx, shallow, flat, "refs/heads/main"); err != nil {
		t.Fatal(err)
	}
	if got := k.repoFormat(ctx, flat); got != "sha256" {
		t.Fatalf("flattened format = %q", got)
	}
}
