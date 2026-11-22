package kura

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

type Repo struct {
	Name     string // host/owner/repo, used as the storage path
	FullName string
	URL      string
	SSH      bool
	creds    tokenSource
}

func (k *Kura) discover(ctx context.Context) ([]Repo, error) {
	c := k.cfg
	var repos []Repo
	seen := map[string]bool{}
	add := func(r Repo) {
		if !seen[strings.ToLower(r.Name)] {
			seen[strings.ToLower(r.Name)] = true
			repos = append(repos, r)
		}
	}
	addGitHub := func(found []ghRepo, creds tokenSource) error {
		for _, g := range found {
			if (g.Fork && !c.IncludeForks) || (g.Archived && !c.IncludeArchived) || !matches(c, g.FullName) {
				continue
			}
			raw := g.CloneURL
			if c.GitProtocol == "ssh" {
				raw, creds = g.SSHURL, nil
			}
			r, err := parseRepo(raw)
			if err != nil {
				return err
			}
			r.creds = creds
			add(r)
		}
		return nil
	}

	ownerCreds := map[string]tokenSource{}
	var fallback tokenSource
	if c.GitHubToken != "" {
		fallback = staticToken(c.GitHubToken)
	}

	switch {
	case k.app != nil:
		installs, err := k.app.installations(ctx, c.GitHubAppInstallationID)
		if err != nil {
			return nil, err
		}
		owners := append(slices.Clone(c.GitHubUsers), c.GitHubOrgs...)
		for _, inst := range installs {
			src := k.app.source(inst.ID)
			ownerCreds[strings.ToLower(inst.Account.Login)] = src
			if len(owners) > 0 && !slices.ContainsFunc(owners, func(o string) bool { return strings.EqualFold(o, inst.Account.Login) }) {
				continue
			}
			if len(owners) == 0 && len(c.Repos) > 0 && c.GitHubAppInstallationID == 0 {
				continue
			}
			token, err := src.Token(ctx)
			if err != nil {
				return nil, err
			}
			found, err := k.gh.list(ctx, "/installation/repositories?per_page=100", token)
			if err != nil {
				return nil, err
			}
			if err := addGitHub(found, src); err != nil {
				return nil, err
			}
		}

	case c.GitHubToken != "" || len(c.GitHubUsers)+len(c.GitHubOrgs) > 0:
		me := ""
		if c.GitHubToken != "" {
			var err error
			if me, err = k.gh.login(ctx, c.GitHubToken); err != nil {
				return nil, err
			}
		}
		users := c.GitHubUsers
		if len(users)+len(c.GitHubOrgs)+len(c.Repos) == 0 {
			users = []string{me}
		}
		var found []ghRepo
		for _, u := range users {
			p := "/users/" + url.PathEscape(u) + "/repos?type=owner&per_page=100"
			if strings.EqualFold(u, me) {
				p = "/user/repos?affiliation=owner&per_page=100"
			}
			r, err := k.gh.list(ctx, p, c.GitHubToken)
			if err != nil {
				return nil, err
			}
			found = append(found, r...)
		}
		for _, o := range c.GitHubOrgs {
			r, err := k.gh.list(ctx, "/orgs/"+url.PathEscape(o)+"/repos?type=all&per_page=100", c.GitHubToken)
			if err != nil {
				return nil, err
			}
			found = append(found, r...)
		}
		if err := addGitHub(found, fallback); err != nil {
			return nil, err
		}
	}

	for _, s := range c.Repos {
		if !strings.Contains(s, ":") && strings.Count(s, "/") == 1 {
			s = "https://" + k.githubHost + "/" + s
			if c.GitProtocol == "ssh" {
				s = "git@" + k.githubHost + ":" + strings.TrimPrefix(s, "https://"+k.githubHost+"/") + ".git"
			}
		}
		r, err := parseRepo(s)
		if err != nil {
			return nil, err
		}
		if u, err := url.Parse(r.URL); err == nil && !r.SSH && u.User == nil && u.Hostname() == k.githubHost {
			owner, _, _ := strings.Cut(r.FullName, "/")
			r.creds = fallback
			if src, ok := ownerCreds[strings.ToLower(owner)]; ok {
				r.creds = src
			}
		}
		add(r)
	}
	return repos, nil
}

func matches(c *Config, name string) bool {
	glob := func(patterns []string) bool {
		for _, p := range patterns {
			if ok, _ := path.Match(strings.ToLower(p), strings.ToLower(name)); ok {
				return true
			}
		}
		return false
	}
	return (len(c.Include) == 0 || glob(c.Include)) && !glob(c.Exclude)
}

var scpLike = regexp.MustCompile(`^(?:[\w.-]+@)?([\w.-]+):(.+)$`)

func parseRepo(raw string) (Repo, error) {
	var host, p string
	var ssh bool
	if m := scpLike.FindStringSubmatch(raw); m != nil && !strings.Contains(raw, "://") {
		host, p, ssh = m[1], m[2], true
	} else {
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" || !slices.Contains([]string{"https", "http", "ssh"}, u.Scheme) {
			return Repo{}, fmt.Errorf("invalid repository URL %q (use https://, ssh:// or git@host:path)", redact(raw))
		}
		host, p, ssh = u.Hostname(), u.Path, u.Scheme == "ssh"
	}
	p = strings.TrimSuffix(strings.Trim(p, "/"), ".git")
	if p == "" || strings.Contains(p, "..") {
		return Repo{}, fmt.Errorf("invalid repository path in %q", redact(raw))
	}
	return Repo{Name: host + "/" + p, FullName: p, URL: raw, SSH: ssh}, nil
}

var userinfo = regexp.MustCompile(`://[^/@\s]+@`)

func redact(s string) string {
	return userinfo.ReplaceAllString(s, "://***@")
}
