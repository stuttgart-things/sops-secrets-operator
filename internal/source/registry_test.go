package source

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/stuttgart-things/sops-secrets-operator/internal/git"
)

func TestReadMissingKey(t *testing.T) {
	r := NewRegistry()
	if _, _, err := r.Read(client.ObjectKey{Name: "nope", Namespace: "x"}, "a.yaml"); err == nil {
		t.Fatal("expected error for unknown key")
	}
}

func TestForgetIsIdempotent(t *testing.T) {
	r := NewRegistry()
	// Forget on an empty registry must not panic.
	r.Forget(client.ObjectKey{Name: "nope", Namespace: "x"})
}

func TestEnsureCachedRejectsInvalidConfig(t *testing.T) {
	r := NewRegistry()
	_, err := r.EnsureCached(context.Background(), client.ObjectKey{Name: "x"}, git.Config{})
	if err == nil {
		t.Fatal("expected error for missing URL")
	}
}

// TestForgetEvictsEntry verifies Forget removes the cached entry created
// by EnsureCached so a subsequent Read fails with "no cache for".
// Uses a bogus URL: git.New succeeds (it only validates URL non-empty),
// then EnsureCloned fails on the clone, but the registry has already
// recorded the entry before that point.
func TestForgetEvictsEntry(t *testing.T) {
	r := NewRegistry()
	root := t.TempDir()
	key := client.ObjectKey{Namespace: "x", Name: "y"}

	_, err := r.EnsureCached(context.Background(), key, git.Config{
		URL:       "file:///nonexistent/path-" + t.Name(),
		Branch:    "main",
		CacheRoot: root,
	})
	if err == nil {
		t.Fatal("expected clone failure for bogus URL")
	}

	// Entry should be readable (well, the Read will fail on the underlying
	// repo, but it confirms the registry knows about the key).
	if _, _, err := r.Read(key, "whatever"); err == nil || !strings.Contains(err.Error(), "open") && !strings.Contains(err.Error(), "no such") {
		// The repo dir was never populated, so Read hits os.ReadFile which
		// returns an ENOENT — anything except "no cache for" proves the
		// entry exists in the registry.
		if err != nil && strings.Contains(err.Error(), "no cache for") {
			t.Fatalf("entry was never recorded: %v", err)
		}
	}

	r.Forget(key)

	_, _, err = r.Read(key, "whatever")
	if err == nil || !strings.Contains(err.Error(), "no cache for") {
		t.Fatalf("expected 'no cache for' after Forget, got %v", err)
	}
}

// TestEnsureCachedUsesRotatedCredentials is a regression test for #109:
// when only the auth credentials of a GitRepository change (same
// URL/Branch/Revision, so the same cache dir), the next fetch must use the
// new credentials instead of those captured by the first Repo.
func TestEnsureCachedUsesRotatedCredentials(t *testing.T) {
	var (
		mu        sync.Mutex
		passwords []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, pw, ok := req.BasicAuth()
		mu.Lock()
		if ok {
			passwords = append(passwords, pw)
		}
		mu.Unlock()
		w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	defer srv.Close()

	r := NewRegistry()
	key := client.ObjectKey{Namespace: "x", Name: "y"}
	root := t.TempDir()
	cfg := func(pw string) git.Config {
		return git.Config{
			URL:       srv.URL + "/repo.git",
			Branch:    "main",
			CacheRoot: root,
			Auth:      git.Auth{Basic: &git.BasicAuth{Username: "u", Password: pw}},
		}
	}
	oldCfg, newCfg := cfg("old-token"), cfg("new-token")

	if _, err := r.EnsureCached(context.Background(), key, oldCfg); err == nil {
		t.Fatal("expected fetch failure against 401 server")
	}
	if _, err := r.EnsureCached(context.Background(), key, newCfg); err == nil {
		t.Fatal("expected fetch failure against 401 server")
	}

	mu.Lock()
	defer mu.Unlock()
	if len(passwords) == 0 {
		t.Fatal("server never received basic-auth credentials")
	}
	if last := passwords[len(passwords)-1]; last != "new-token" {
		t.Fatalf("second EnsureCached authenticated with %q, want %q (all: %v)", last, "new-token", passwords)
	}
}
