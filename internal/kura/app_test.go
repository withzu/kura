package kura

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGitHubAppDiscovery(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))

	verifyJWT := func(r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
		if len(parts) != 3 {
			t.Fatalf("%s: expected a JWT", r.URL.Path)
		}
		sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], sig); err != nil {
			t.Fatalf("invalid JWT signature: %v", err)
		}
		claims, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var c struct{ Iss string }
		_ = json.Unmarshal(claims, &c)
		if c.Iss != "42" {
			t.Fatalf("iss = %q", c.Iss)
		}
	}

	tokenRequests := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/installations":
			verifyJWT(r)
			fmt.Fprint(w, `[{"id":1,"account":{"login":"acme"}},{"id":2,"account":{"login":"other"}}]`)
		case "/app/installations/1/access_tokens":
			verifyJWT(r)
			tokenRequests++
			fmt.Fprintf(w, `{"token":"ghs_one","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/installation/repositories":
			if r.Header.Get("Authorization") != "Bearer ghs_one" {
				t.Fatalf("unexpected auth %q", r.Header.Get("Authorization"))
			}
			if r.URL.Query().Get("page") == "" {
				w.Header().Set("Link", fmt.Sprintf(`<%s/installation/repositories?page=2>; rel="next"`, srv.URL))
				fmt.Fprint(w, `{"total_count":3,"repositories":[{"full_name":"acme/api","clone_url":"https://github.com/acme/api.git"},{"full_name":"acme/fork","clone_url":"https://github.com/acme/fork.git","fork":true}]}`)
				return
			}
			fmt.Fprint(w, `{"total_count":3,"repositories":[{"full_name":"acme/web","clone_url":"https://github.com/acme/web.git"}]}`)
		default:
			t.Fatalf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()

	cfg := &Config{GitHubAPI: srv.URL, GitHubAppID: "42", GitHubAppKey: strings.ReplaceAll(pemKey, "\n", `\n`), GitHubOrgs: []string{"acme"}, GitProtocol: "https", Repos: []string{"acme/extra"}}
	app, err := newGitHubApp(newGitHub(srv.URL), cfg.GitHubAppID, cfg.GitHubAppKey)
	if err != nil {
		t.Fatal(err)
	}
	k := &Kura{cfg: cfg, gh: app.gh, app: app, githubHost: "github.com", log: slog.New(slog.NewTextHandler(io.Discard, nil))}

	repos, err := k.discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range repos {
		names = append(names, r.Name)
		env, err := k.gitEnv(t.Context(), r)
		if err != nil {
			t.Fatal(err)
		}
		want := "GIT_CONFIG_VALUE_0=Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:ghs_one"))
		if env[len(env)-1] != want {
			t.Fatalf("%s: missing installation token in git env", r.Name)
		}
	}
	if got := strings.Join(names, ","); got != "github.com/acme/api,github.com/acme/web,github.com/acme/extra" {
		t.Fatalf("repos = %s", got)
	}
	if tokenRequests != 1 {
		t.Fatalf("installation token should be cached, got %d requests", tokenRequests)
	}
}
