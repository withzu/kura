package kura

import (
	"context"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type Kura struct {
	cfg        *Config
	store      *Store
	log        *slog.Logger
	gh         *GitHub
	app        *githubApp
	githubHost string
	sshCommand string
	tmp        string
	mu         sync.Mutex
}

func New(ctx context.Context, cfg *Config, log *slog.Logger) (*Kura, error) {
	k := &Kura{cfg: cfg, log: log, gh: newGitHub(cfg.GitHubAPI), githubHost: "github.com"}
	if u, err := url.Parse(cfg.GitHubAPI); err == nil && u.Hostname() != "api.github.com" {
		k.githubHost = u.Hostname()
	}
	if cfg.GitHubAppID != "" {
		app, err := newGitHubApp(k.gh, cfg.GitHubAppID, cfg.GitHubAppKey)
		if err != nil {
			return nil, err
		}
		k.app = app
	}
	if cfg.SSHKey != "" {
		if err := k.setupSSH(ctx); err != nil {
			k.Close()
			return nil, err
		}
	}
	store, err := newStore(ctx, cfg.S3)
	if err != nil {
		k.Close()
		return nil, err
	}
	k.store = store
	return k, nil
}

func (k *Kura) Close() {
	if k.tmp != "" {
		os.RemoveAll(k.tmp)
	}
}

// Wait blocks until a running backup has finished.
func (k *Kura) Wait() {
	k.mu.Lock()
	k.mu.Unlock()
}

// setupSSH writes the key to a private temp dir because ssh only reads keys from files.
// GitHub host keys are fetched from the API over TLS so they do not have to be trusted on first use.
func (k *Kura) setupSSH(ctx context.Context) error {
	dir, err := os.MkdirTemp("", "kura-ssh-")
	if err != nil {
		return err
	}
	k.tmp = dir
	key := filepath.Join(dir, "id")
	if err := os.WriteFile(key, []byte(strings.TrimSpace(strings.ReplaceAll(k.cfg.SSHKey, `\n`, "\n"))+"\n"), 0o600); err != nil {
		return err
	}

	knownHosts := k.cfg.SSHKnownHosts
	strict := "yes"
	if knownHosts == "" {
		strict = "accept-new"
		keys, err := k.gh.sshKeys(ctx)
		if err != nil {
			k.log.Warn("could not fetch GitHub host keys, falling back to trust on first use", "err", err)
		}
		for _, hk := range keys {
			knownHosts += k.githubHost + " " + hk + "\n"
		}
	}
	hosts := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(hosts, []byte(knownHosts), 0o600); err != nil {
		return err
	}
	k.sshCommand = fmt.Sprintf("ssh -i '%s' -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile='%s' -o StrictHostKeyChecking=%s", key, hosts, strict)
	return nil
}

// gitEnv passes credentials through GIT_CONFIG_* so tokens never appear in argv or on disk.
func (k *Kura) gitEnv(ctx context.Context, r Repo) ([]string, error) {
	e := append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C")
	if r.SSH {
		if k.sshCommand == "" {
			return nil, fmt.Errorf("%s uses SSH but KURA_SSH_KEY is not set", r.Name)
		}
		return append(e, "GIT_SSH_COMMAND="+k.sshCommand), nil
	}
	if r.creds != nil {
		token, err := r.creds.Token(ctx)
		if err != nil {
			return nil, err
		}
		basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + token))
		e = append(e,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http.extraHeader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+basic,
		)
	}
	return e, nil
}
