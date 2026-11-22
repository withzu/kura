package kura

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

var Version = "dev"

type ghRepo struct {
	FullName string `json:"full_name"`
	CloneURL string `json:"clone_url"`
	SSHURL   string `json:"ssh_url"`
	Fork     bool   `json:"fork"`
	Archived bool   `json:"archived"`
}

type GitHub struct {
	api  string
	http *http.Client
}

func newGitHub(api string) *GitHub {
	return &GitHub{api: api, http: &http.Client{Timeout: 30 * time.Second}}
}

func (g *GitHub) do(ctx context.Context, method, u, token string, v any) (http.Header, error) {
	if !strings.HasPrefix(u, "http") {
		u = g.api + u
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "kura/"+Version)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := g.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		var e struct{ Message string }
		_ = json.NewDecoder(res.Body).Decode(&e)
		return nil, fmt.Errorf("github: %s %s: %s %s", method, strings.TrimPrefix(u, g.api), res.Status, e.Message)
	}
	return res.Header, json.NewDecoder(res.Body).Decode(v)
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// list follows pagination and accepts both plain arrays and {"repositories": [...]} pages.
func (g *GitHub) list(ctx context.Context, p, token string) ([]ghRepo, error) {
	var all []ghRepo
	for u := p; u != ""; {
		var raw json.RawMessage
		h, err := g.do(ctx, http.MethodGet, u, token, &raw)
		if err != nil {
			return nil, err
		}
		var page []ghRepo
		if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
			var wrapped struct{ Repositories []ghRepo }
			err = json.Unmarshal(raw, &wrapped)
			page = wrapped.Repositories
		} else {
			err = json.Unmarshal(raw, &page)
		}
		if err != nil {
			return nil, err
		}
		all = append(all, page...)
		u = ""
		if m := nextLink.FindStringSubmatch(h.Get("Link")); m != nil {
			u = m[1]
		}
	}
	return all, nil
}

func (g *GitHub) login(ctx context.Context, token string) (string, error) {
	var u struct{ Login string }
	_, err := g.do(ctx, http.MethodGet, "/user", token, &u)
	return u.Login, err
}

func (g *GitHub) sshKeys(ctx context.Context) ([]string, error) {
	var meta struct {
		SSHKeys []string `json:"ssh_keys"`
	}
	_, err := g.do(ctx, http.MethodGet, "/meta", "", &meta)
	return meta.SSHKeys, err
}

type tokenSource interface {
	Token(ctx context.Context) (string, error)
}

type staticToken string

func (t staticToken) Token(context.Context) (string, error) { return string(t), nil }

type githubApp struct {
	gh  *GitHub
	id  string
	key *rsa.PrivateKey

	mu     sync.Mutex
	tokens map[int64]*installationToken
}

type installation struct {
	ID      int64 `json:"id"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
}

func newGitHubApp(gh *GitHub, id, key string) (*githubApp, error) {
	block, _ := pem.Decode([]byte(strings.ReplaceAll(key, `\n`, "\n")))
	if block == nil {
		return nil, errors.New("KURA_GITHUB_APP_PRIVATE_KEY: not a PEM encoded key")
	}
	var rsaKey *rsa.PrivateKey
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		rsaKey = k
	} else if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		var ok bool
		if rsaKey, ok = k.(*rsa.PrivateKey); !ok {
			return nil, errors.New("KURA_GITHUB_APP_PRIVATE_KEY: expected an RSA key")
		}
	} else {
		return nil, fmt.Errorf("KURA_GITHUB_APP_PRIVATE_KEY: %w", err)
	}
	return &githubApp{gh: gh, id: id, key: rsaKey, tokens: map[int64]*installationToken{}}, nil
}

func (a *githubApp) jwt() (string, error) {
	now := time.Now()
	enc := base64.RawURLEncoding
	header := enc.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, _ := json.Marshal(map[string]any{"iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(), "iss": a.id})
	unsigned := header + "." + enc.EncodeToString(claims)
	digest := sha256.Sum256([]byte(unsigned))
	sig, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", err
	}
	return unsigned + "." + enc.EncodeToString(sig), nil
}

func (a *githubApp) installations(ctx context.Context, only int64) ([]installation, error) {
	jwt, err := a.jwt()
	if err != nil {
		return nil, err
	}
	if only != 0 {
		var inst installation
		_, err := a.gh.do(ctx, http.MethodGet, "/app/installations/"+strconv.FormatInt(only, 10), jwt, &inst)
		return []installation{inst}, err
	}
	var all []installation
	for page := 1; ; page++ {
		var batch []installation
		if _, err := a.gh.do(ctx, http.MethodGet, fmt.Sprintf("/app/installations?per_page=100&page=%d", page), jwt, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < 100 {
			return all, nil
		}
	}
}

func (a *githubApp) source(id int64) *installationToken {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.tokens[id] == nil {
		a.tokens[id] = &installationToken{app: a, id: id}
	}
	return a.tokens[id]
}

type installationToken struct {
	app     *githubApp
	id      int64
	mu      sync.Mutex
	token   string
	expires time.Time
}

func (t *installationToken) Token(ctx context.Context) (string, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if time.Until(t.expires) > 10*time.Minute {
		return t.token, nil
	}
	jwt, err := t.app.jwt()
	if err != nil {
		return "", err
	}
	var res struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if _, err := t.app.gh.do(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", t.id), jwt, &res); err != nil {
		return "", err
	}
	t.token, t.expires = res.Token, res.ExpiresAt
	return t.token, nil
}
