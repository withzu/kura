package kura

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const maxAttempts = 3

type status int

const (
	statusUpdated status = iota
	statusUnchanged
	statusEmpty
	statusFailed
)

type result struct {
	repo   Repo
	status status
	size   int64
	err    error
}

func (k *Kura) Run(ctx context.Context) error {
	if !k.mu.TryLock() {
		k.log.Warn("previous run still in progress, skipping")
		return nil
	}
	defer k.mu.Unlock()

	start := time.Now()
	k.log.Info("backup run started")
	err := k.run(ctx)
	if errors.Is(err, context.Canceled) {
		k.log.Warn("backup run interrupted")
		return err
	}
	if err != nil {
		k.log.Error("backup run failed", "err", err, "duration", time.Since(start).Round(time.Millisecond).String())
		k.ping(ctx, k.cfg.FailureURL, err.Error())
		return err
	}
	k.ping(ctx, k.cfg.HealthcheckURL, "ok")
	return nil
}

func (k *Kura) run(ctx context.Context) error {
	start := time.Now()
	repos, err := k.discover(ctx)
	if err != nil {
		return err
	}
	k.log.Info("repositories discovered", "count", len(repos))

	jobs := make(chan Repo)
	results := make(chan result)
	var wg sync.WaitGroup
	for range k.cfg.Concurrency {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range jobs {
				results <- k.backupWithRetry(ctx, r)
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, r := range repos {
			select {
			case jobs <- r:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()

	counts := map[status]int{}
	var total int64
	var failed []string
	for res := range results {
		counts[res.status]++
		total += res.size
		log := k.log.With("repo", res.repo.Name)
		switch res.status {
		case statusUpdated:
			log.Info("backed up", "size", humanBytes(res.size))
		case statusUnchanged:
			log.Debug("unchanged, skipped")
		case statusEmpty:
			log.Info("empty repository, skipped")
		case statusFailed:
			log.Error("backup failed", "err", res.err)
			failed = append(failed, res.repo.Name)
		}
	}

	k.log.Info("backup run finished",
		"updated", counts[statusUpdated],
		"unchanged", counts[statusUnchanged],
		"empty", counts[statusEmpty],
		"failed", counts[statusFailed],
		"uploaded", humanBytes(total),
		"duration", time.Since(start).Round(time.Millisecond).String(),
	)
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(failed) > 0 {
		return fmt.Errorf("%d of %d repositories failed: %s", len(failed), len(repos), strings.Join(failed, ", "))
	}
	return nil
}

func (k *Kura) backupWithRetry(ctx context.Context, r Repo) result {
	var res result
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		res = k.backup(ctx, r)
		if res.status != statusFailed || ctx.Err() != nil {
			return res
		}
		if attempt < maxAttempts {
			k.log.Warn("backup attempt failed, retrying", "repo", r.Name, "attempt", attempt, "err", res.err)
			select {
			case <-time.After(time.Duration(attempt*attempt) * 5 * time.Second):
			case <-ctx.Done():
				return res
			}
		}
	}
	return res
}

func (k *Kura) backup(ctx context.Context, r Repo) result {
	res := result{repo: r, status: statusFailed}
	fail := func(err error) result { res.err = err; return res }

	out, err := k.git(ctx, r, "", "ls-remote", "--symref", r.URL)
	if err != nil {
		return fail(err)
	}
	fingerprint, head, empty := parseRefs(out)
	if empty {
		res.status = statusEmpty
		return res
	}
	latest := k.cfg.History == HistoryLatest
	if latest {
		// Switching modes has to write a new snapshot.
		fingerprint = hash(fingerprint + "\nhistory=" + HistoryLatest)
	}

	existing, err := k.store.snapshots(ctx, r)
	if err != nil {
		return fail(fmt.Errorf("list snapshots: %w", err))
	}
	if n := len(existing); n > 0 {
		if fp, err := k.store.fingerprint(ctx, existing[n-1]); err == nil && fp == fingerprint {
			res.status = statusUnchanged
			return res
		}
	}

	scratch := filepath.Join(k.cfg.WorkDir, "kura-"+hash(r.Name)[:16])
	var dir string
	switch {
	case latest:
		// Never cached, so old history cannot leak into a shallow clone.
		dir = scratch + ".shallow.git"
		os.RemoveAll(dir)
		defer os.RemoveAll(dir)
	case k.cfg.CacheDir != "":
		dir = filepath.Join(k.cfg.CacheDir, filepath.FromSlash(r.Name)+".git")
	default:
		dir = scratch + ".git"
		defer os.RemoveAll(dir)
	}
	// fetch keeps the local object format, so a clone in the wrong one is recreated.
	format := objectFormat(out)
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil || k.repoFormat(ctx, dir) != format {
		os.RemoveAll(dir)
		if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
			return fail(err)
		}
		if _, err := k.git(ctx, r, "", "init", "--bare", "--quiet", "--object-format="+format, dir); err != nil {
			return fail(err)
		}
	}
	fetch := []string{"fetch", "--quiet", "--prune", "--no-tags", "--force"}
	if latest {
		fetch = append(fetch, "--depth", "1")
	}
	fetch = append(fetch, r.URL, "+refs/heads/*:refs/heads/*", "+refs/tags/*:refs/tags/*")
	if _, err := k.git(ctx, r, dir, fetch...); err != nil {
		return fail(err)
	}
	if head != "" {
		if _, err := k.git(ctx, r, dir, "symbolic-ref", "HEAD", head); err != nil {
			return fail(err)
		}
	}

	bundleDir := dir
	if latest {
		bundleDir = strings.TrimSuffix(dir, ".git") + ".flat.git"
		os.RemoveAll(bundleDir)
		defer os.RemoveAll(bundleDir)
		if err := k.flatten(ctx, dir, bundleDir, head); err != nil {
			return fail(err)
		}
	}

	key := k.store.dir(r) + time.Now().UTC().Format("20060102T150405Z") + bundleExt
	size, err := k.upload(ctx, r, bundleDir, key, fingerprint)
	if err != nil {
		return fail(err)
	}
	res.status, res.size = statusUpdated, size

	if k.cfg.Retention > 0 {
		existing = append(existing, key)
		for _, old := range existing[:max(0, len(existing)-k.cfg.Retention)] {
			if err := k.store.remove(ctx, old); err != nil {
				k.log.Warn("failed to remove old snapshot", "key", old, "err", err)
			}
		}
	}
	return res
}

func (k *Kura) upload(ctx context.Context, r Repo, dir, key, fingerprint string) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	env, err := k.gitEnv(ctx, r)
	if err != nil {
		return 0, err
	}
	pr, pw := io.Pipe()
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", "bundle", "create", "--quiet", "-", "--all")
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdout = pw
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	done := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		if err != nil {
			err = fmt.Errorf("git bundle: %w: %s", err, strings.TrimSpace(stderr.String()))
		}
		pw.CloseWithError(err)
		done <- err
	}()

	size, err := k.store.put(ctx, key, pr, fingerprint)
	if err != nil {
		cancel()
		pr.CloseWithError(err)
	}
	if gitErr := <-done; gitErr != nil && err == nil {
		err = gitErr
	}
	if err != nil {
		return 0, fmt.Errorf("upload %s: %w", key, err)
	}
	return size, nil
}

// flatten rewrites every tip of the shallow repository src as a parentless commit in dst.
// A bundle of a shallow repository cannot be cloned because the parents are missing.
func (k *Kura) flatten(ctx context.Context, src, dst, head string) error {
	if _, err := k.git(ctx, Repo{}, "", "init", "--bare", "--quiet", "--object-format="+k.repoFormat(ctx, src), dst); err != nil {
		return err
	}
	env, err := k.gitEnv(ctx, Repo{})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	export := exec.CommandContext(ctx, "git", "fast-export", "--all", "--signed-tags=strip", "--reencode=no")
	export.Dir, export.Env = src, env
	var exportErr, importErr bytes.Buffer
	export.Stderr = &exportErr
	stream, err := export.StdoutPipe()
	if err != nil {
		return err
	}
	imp := exec.CommandContext(ctx, "git", "fast-import", "--quiet")
	imp.Dir, imp.Env = dst, env
	imp.Stdin = stream
	imp.Stderr = &importErr
	if err := export.Start(); err != nil {
		return err
	}
	if err := imp.Run(); err != nil {
		cancel()
		_ = export.Wait()
		return fmt.Errorf("git fast-import: %w: %s", err, strings.TrimSpace(importErr.String()))
	}
	if err := export.Wait(); err != nil {
		return fmt.Errorf("git fast-export: %w: %s", err, strings.TrimSpace(exportErr.String()))
	}
	if head != "" {
		if _, err := k.git(ctx, Repo{}, dst, "symbolic-ref", "HEAD", head); err != nil {
			return err
		}
	}
	return nil
}

func (k *Kura) git(ctx context.Context, r Repo, dir string, args ...string) ([]byte, error) {
	env, err := k.gitEnv(ctx, r)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = env
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", args[0], err, redact(strings.TrimSpace(stderr.String())))
	}
	return out, nil
}

func parseRefs(out []byte) (fingerprint, head string, empty bool) {
	var lines []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if target, ok := strings.CutPrefix(line, "ref: "); ok {
			if t, name, _ := strings.Cut(target, "\t"); name == "HEAD" {
				head = t
				lines = append(lines, "HEAD -> "+t)
			}
			continue
		}
		_, ref, _ := strings.Cut(line, "\t")
		if strings.HasPrefix(ref, "refs/heads/") || strings.HasPrefix(ref, "refs/tags/") {
			lines = append(lines, line)
		}
	}
	slices.Sort(lines)
	hasRefs := slices.ContainsFunc(lines, func(l string) bool { return !strings.HasPrefix(l, "HEAD -> ") })
	return hash(strings.Join(lines, "\n")), head, !hasRefs
}

func objectFormat(out []byte) string {
	for line := range strings.SplitSeq(strings.TrimSpace(string(out)), "\n") {
		if id, _, ok := strings.Cut(line, "\t"); ok && !strings.HasPrefix(line, "ref: ") {
			if len(id) == 64 {
				return "sha256"
			}
			return "sha1"
		}
	}
	return "sha1"
}

func (k *Kura) repoFormat(ctx context.Context, dir string) string {
	out, err := k.git(ctx, Repo{}, "", "--git-dir="+dir, "rev-parse", "--show-object-format")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (k *Kura) ping(ctx context.Context, url, body string) {
	if url == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := post(ctx, url, body); err != nil {
		k.log.Warn("healthcheck ping failed", "err", err)
	}
}

func post(ctx context.Context, url, body string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		return err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	res.Body.Close()
	if res.StatusCode >= 300 {
		return errors.New(res.Status)
	}
	return nil
}

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
