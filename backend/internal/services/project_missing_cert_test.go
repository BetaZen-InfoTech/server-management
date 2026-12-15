package services

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAcmeReachable(t *testing.T) {
	root := t.TempDir()
	here := httptest.NewServer(http.FileServer(http.Dir(root)))
	defer here.Close()
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte("<html>some other server</html>"))
	}))
	defer elsewhere.Close()
	ctx := context.Background()

	if !acmeReachable(ctx, root, strings.TrimPrefix(here.URL, "http://")) {
		t.Error("a name served from this server's challenge folder must pass")
	}
	if acmeReachable(ctx, root, strings.TrimPrefix(elsewhere.URL, "http://")) {
		t.Error("a name that answers from another server must not pass")
	}
	if acmeReachable(ctx, root, "127.0.0.1:1") {
		t.Error("a name that does not answer must not pass")
	}
	left, _ := os.ReadDir(filepath.Join(root, ".well-known", "acme-challenge"))
	if len(left) != 0 {
		t.Errorf("test files left behind: %d", len(left))
	}
}
