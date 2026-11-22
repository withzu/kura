package kura

import "testing"

func TestParseRefs(t *testing.T) {
	out := []byte("ref: refs/heads/main\tHEAD\n" +
		"aaa\tHEAD\n" +
		"aaa\trefs/heads/main\n" +
		"bbb\trefs/tags/v1\n" +
		"ccc\trefs/pull/1/head\n")
	fp, head, empty := parseRefs(out)
	if head != "refs/heads/main" || empty {
		t.Fatalf("head=%q empty=%v", head, empty)
	}
	fp2, _, _ := parseRefs([]byte("ref: refs/heads/main\tHEAD\naaa\trefs/heads/main\nbbb\trefs/tags/v1\nddd\trefs/pull/2/head\n"))
	if fp != fp2 {
		t.Fatal("fingerprint must ignore pull refs")
	}
	fp3, _, _ := parseRefs([]byte("ref: refs/heads/main\tHEAD\naab\trefs/heads/main\nbbb\trefs/tags/v1\n"))
	if fp == fp3 {
		t.Fatal("fingerprint must change when a branch moves")
	}
	if _, _, empty := parseRefs([]byte("")); !empty {
		t.Fatal("expected empty repository")
	}
}

func TestParseRepo(t *testing.T) {
	r, err := parseRepo("https://user:secret@gitlab.com/group/sub/project.git")
	if err != nil || r.Name != "gitlab.com/group/sub/project" || r.FullName != "group/sub/project" {
		t.Fatalf("%+v %v", r, err)
	}
	for _, raw := range []string{"git@github.com:withzu/kura.git", "ssh://git@github.com/withzu/kura.git"} {
		r, err := parseRepo(raw)
		if err != nil || !r.SSH || r.Name != "github.com/withzu/kura" {
			t.Fatalf("%s: %+v %v", raw, r, err)
		}
	}
	if _, err := parseRepo("ftp://example.com/x.git"); err == nil {
		t.Fatal("ftp urls must be rejected")
	}
	if got := redact("https://user:secret@gitlab.com/x"); got != "https://***@gitlab.com/x" {
		t.Fatal(got)
	}
}

func TestMatches(t *testing.T) {
	c := &Config{Include: []string{"withzu/*"}, Exclude: []string{"*/legacy-*"}}
	for name, want := range map[string]bool{
		"withzu/kura":       true,
		"WithZu/Kura":       true,
		"withzu/legacy-api": false,
		"other/kura":        false,
	} {
		if matches(c, name) != want {
			t.Errorf("matches(%q) != %v", name, want)
		}
	}
}
