package github

import (
	"context"
	"crypto/sha1"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lacuna/internal/distill/provider"
	"lacuna/internal/storage"
)

func TestTruncatedTreeResumesWithoutBlobDownload(t *testing.T) {
	commit, treeID, child := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	content := []byte("package sample\n\nfunc add(a, b int) int { return a + b }\n")
	blob := fmt.Sprintf("%x", sha1.Sum(append(fmt.Appendf(nil, "blob %d\x00", len(content)), content...)))
	var blobGets, conditional atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.URL.Path, "/git/blobs/"):
			blobGets.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"sha": blob, "encoding": "base64", "content": content})
		case r.Header.Get("If-None-Match") == "fixture":
			conditional.Add(1)
			w.WriteHeader(304)
		default:
			w.Header().Set("ETag", "fixture")
			var body any
			switch {
			case strings.HasSuffix(r.URL.Path, "/license"):
				body = map[string]any{"license": map[string]string{"spdx_id": "MIT"}}
			case strings.Contains(r.URL.Path, "/commits/"):
				body = map[string]any{"sha": commit, "commit": map[string]any{"tree": map[string]string{"sha": treeID}}}
			case r.URL.Query().Get("recursive") == "1":
				body = tree{Truncated: true}
			case strings.HasSuffix(r.URL.Path, treeID):
				body = tree{Entries: []entry{{Path: "src", Mode: "040000", Type: "tree", SHA: child}}}
			case strings.HasSuffix(r.URL.Path, child):
				body = tree{Entries: []entry{{Path: "main.go", Mode: "100644", Type: "blob", SHA: blob, Size: int64(len(content))}}}
			default:
				body = map[string]any{"private": false, "license": map[string]string{"spdx_id": "MIT"}}
			}
			json.NewEncoder(w).Encode(body)
		}
	}))
	defer server.Close()
	ctx := context.Background()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "fixture.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	client := Client{DB: db, HTTP: provider.HTTP(5*time.Second, time.Second, time.Second, 1), BaseURL: server.URL, Remaining: 1 << 20}
	for range 2 {
		if err = client.Collect(ctx, "fixture/repo", commit, "", []string{"MIT"}, nil, 10); err != nil {
			t.Fatal(err)
		}
	}
	if blobGets.Load() != 1 || conditional.Load() < 4 {
		t.Fatalf("unexpected request pattern: blobs=%d conditional=%d", blobGets.Load(), conditional.Load())
	}
	var seen int
	if err = db.QueryRow("SELECT count(*) FROM origins WHERE path='src/main.go' AND revision=?", commit).Scan(&seen); err != nil || seen != 1 {
		t.Fatalf("expected exact blob provenance: %d / %v", seen, err)
	}
}
