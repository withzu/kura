package kura

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// History modes: HistoryFull keeps every commit of every branch and tag,
// HistoryLatest keeps only the tip of each branch and tag as a commit without parents.
const (
	HistoryFull   = "full"
	HistoryLatest = "latest"
)

type Config struct {
	Schedule       string
	RunOnStart     bool
	Concurrency    int
	Retention      int
	History        string
	CacheDir       string
	WorkDir        string
	HealthcheckURL string
	FailureURL     string
	LogFormat      string
	LogLevel       string

	GitHubToken             string
	GitHubAppID             string
	GitHubAppKey            string
	GitHubAppInstallationID int64
	GitHubAPI               string
	GitProtocol             string
	SSHKey                  string
	SSHKnownHosts           string
	GitHubUsers             []string
	GitHubOrgs              []string
	IncludeForks            bool
	IncludeArchived         bool
	Include                 []string
	Exclude                 []string
	Repos                   []string

	S3 S3Config
}

type S3Config struct {
	Endpoint     string
	Secure       bool
	Region       string
	Bucket       string
	AccessKey    string
	SecretKey    string
	Prefix       string
	PathStyle    bool
	CreateBucket bool
}

func LoadConfig() (*Config, error) {
	var errs []error
	c := &Config{
		Schedule:       env("KURA_SCHEDULE", "@daily"),
		RunOnStart:     envBool("KURA_RUN_ON_START", true, &errs),
		Concurrency:    envInt("KURA_CONCURRENCY", 2, &errs),
		Retention:      envInt("KURA_RETENTION", 10, &errs),
		History:        strings.ToLower(env("KURA_HISTORY", HistoryFull)),
		CacheDir:       env("KURA_CACHE_DIR", ""),
		WorkDir:        env("KURA_WORK_DIR", os.TempDir()),
		HealthcheckURL: env("KURA_HEALTHCHECK_URL", ""),
		FailureURL:     env("KURA_HEALTHCHECK_FAIL_URL", ""),
		LogFormat:      env("KURA_LOG_FORMAT", "text"),
		LogLevel:       env("KURA_LOG_LEVEL", "info"),

		GitHubToken:     env("KURA_GITHUB_TOKEN", env("GITHUB_TOKEN", "")),
		GitHubAppID:     env("KURA_GITHUB_APP_ID", ""),
		GitHubAppKey:    env("KURA_GITHUB_APP_PRIVATE_KEY", ""),
		GitProtocol:     strings.ToLower(env("KURA_GIT_PROTOCOL", "https")),
		SSHKey:          env("KURA_SSH_KEY", ""),
		SSHKnownHosts:   env("KURA_SSH_KNOWN_HOSTS", ""),
		GitHubAPI:       strings.TrimRight(env("KURA_GITHUB_API_URL", "https://api.github.com"), "/"),
		GitHubUsers:     envList("KURA_GITHUB_USERS"),
		GitHubOrgs:      envList("KURA_GITHUB_ORGS"),
		IncludeForks:    envBool("KURA_GITHUB_INCLUDE_FORKS", false, &errs),
		IncludeArchived: envBool("KURA_GITHUB_INCLUDE_ARCHIVED", true, &errs),
		Include:         envList("KURA_INCLUDE"),
		Exclude:         envList("KURA_EXCLUDE"),
		Repos:           envList("KURA_REPOS"),
	}

	c.GitHubAppInstallationID = int64(envInt("KURA_GITHUB_APP_INSTALLATION_ID", 0, &errs))

	endpoint := env("KURA_S3_ENDPOINT", "https://s3.amazonaws.com")
	if !strings.Contains(endpoint, "://") {
		endpoint = "https://" + endpoint
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" {
		errs = append(errs, fmt.Errorf("KURA_S3_ENDPOINT: invalid endpoint %q", endpoint))
	} else {
		c.S3.Endpoint = u.Host
		c.S3.Secure = u.Scheme != "http"
	}
	c.S3.Region = env("KURA_S3_REGION", env("AWS_REGION", ""))
	c.S3.Bucket = env("KURA_S3_BUCKET", "")
	c.S3.AccessKey = env("KURA_S3_ACCESS_KEY", env("AWS_ACCESS_KEY_ID", ""))
	c.S3.SecretKey = env("KURA_S3_SECRET_KEY", env("AWS_SECRET_ACCESS_KEY", ""))
	c.S3.Prefix = strings.Trim(env("KURA_S3_PREFIX", ""), "/")
	c.S3.PathStyle = envBool("KURA_S3_PATH_STYLE", false, &errs)
	c.S3.CreateBucket = envBool("KURA_S3_CREATE_BUCKET", false, &errs)

	if c.S3.Bucket == "" {
		errs = append(errs, errors.New("KURA_S3_BUCKET is required"))
	}
	if (c.S3.AccessKey == "") != (c.S3.SecretKey == "") {
		errs = append(errs, errors.New("KURA_S3_ACCESS_KEY and KURA_S3_SECRET_KEY must be set together"))
	}
	if c.Concurrency < 1 {
		errs = append(errs, errors.New("KURA_CONCURRENCY must be at least 1"))
	}
	if c.Retention < 0 {
		errs = append(errs, errors.New("KURA_RETENTION must not be negative"))
	}
	if c.History != HistoryFull && c.History != HistoryLatest {
		errs = append(errs, fmt.Errorf("KURA_HISTORY: expected %s or %s, got %q", HistoryFull, HistoryLatest, c.History))
	}
	if (c.GitHubAppID == "") != (c.GitHubAppKey == "") {
		errs = append(errs, errors.New("KURA_GITHUB_APP_ID and KURA_GITHUB_APP_PRIVATE_KEY must be set together"))
	}
	if c.GitHubAppID != "" && c.GitHubToken != "" {
		errs = append(errs, errors.New("use either KURA_GITHUB_TOKEN or a GitHub App, not both"))
	}
	if c.GitProtocol != "https" && c.GitProtocol != "ssh" {
		errs = append(errs, fmt.Errorf("KURA_GIT_PROTOCOL: expected https or ssh, got %q", c.GitProtocol))
	}
	if c.GitProtocol == "ssh" && c.SSHKey == "" {
		errs = append(errs, errors.New("KURA_GIT_PROTOCOL=ssh requires KURA_SSH_KEY"))
	}
	if len(c.GitHubUsers)+len(c.GitHubOrgs)+len(c.Repos) == 0 && c.GitHubToken == "" && c.GitHubAppID == "" {
		errs = append(errs, errors.New("nothing to back up: set KURA_GITHUB_TOKEN, a GitHub App, KURA_GITHUB_USERS, KURA_GITHUB_ORGS or KURA_REPOS"))
	}
	return c, errors.Join(errs...)
}

// env reads key, falling back to the contents of the file named by key_FILE (Docker secrets).
func env(key, def string) string {
	if v, ok := os.LookupEnv(key); ok && v != "" {
		return v
	}
	if f := os.Getenv(key + "_FILE"); f != "" {
		if b, err := os.ReadFile(f); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	return def
}

func envBool(key string, def bool, errs *[]error) bool {
	v := env(key, "")
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: expected true or false, got %q", key, v))
		return def
	}
	return b
}

func envInt(key string, def int, errs *[]error) int {
	v := env(key, "")
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s: expected a number, got %q", key, v))
		return def
	}
	return n
}

func envList(key string) []string {
	return strings.FieldsFunc(env(key, ""), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n' || r == '\t' || r == '\r'
	})
}
