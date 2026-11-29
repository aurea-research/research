package github

import (
	"context"
	"crypto/sha1"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"lacuna/internal/collector"
	"lacuna/internal/distill/provider"
	"lacuna/internal/storage"
)

var repoPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+$`)
var shaPattern = regexp.MustCompile(`^[a-f0-9]{40}$`)

type Client struct {
	DB             *sql.DB
	HTTP           *http.Client
	BaseURL, Token string
	Remaining      int64
}

type entry struct {
	Path, Mode, Type, SHA string
	Size                  int64
}

type tree struct {
	Entries   []entry `json:"tree"`
	Truncated bool
}

func (c *Client) Collect(ctx context.Context, repo, revision, group string, licenses, extensions []string, maxFiles int) error {
	if !repoPattern.MatchString(repo) || !shaPattern.MatchString(revision) || maxFiles < 1 {
		return errors.New("GitHub requires owner/repo, a full commit SHA and a positive file limit")
	}
	repo = strings.ToLower(repo)
	base := "/repos/" + repo
	var metadata struct {
		Private bool
		Source  *struct {
			Name string `json:"full_name"`
		}
		License *struct {
			ID string `json:"spdx_id"`
		}
	}
	if err := c.get(ctx, base, true, &metadata); err != nil {
		return err
	}
	if metadata.Private || metadata.License == nil || !slices.Contains(licenses, metadata.License.ID) {
		return errors.New("repository license or public status not allowed")
	}
	var policy struct {
		License *struct {
			ID string `json:"spdx_id"`
		}
	}
	if err := c.get(ctx, base+"/license?ref="+revision, true, &policy); err != nil {
		return err
	}
	if policy.License == nil || policy.License.ID != metadata.License.ID {
		return errors.New("pinned revision license differs from repository metadata")
	}
	if group == "" && metadata.Source != nil && repoPattern.MatchString(metadata.Source.Name) {
		group = strings.ToLower(metadata.Source.Name)
	}
	if err := collector.RegisterGroup(ctx, c.DB, repo, group); err != nil {
		return err
	}
	var commit struct {
		SHA    string
		Commit struct{ Tree struct{ SHA string } }
	}
	if err := c.get(ctx, base+"/commits/"+revision, true, &commit); err != nil {
		return err
	}
	if commit.SHA != revision || !shaPattern.MatchString(commit.Commit.Tree.SHA) {
		return errors.New("GitHub commit identity mismatch")
	}
	var recursive tree
	if err := c.get(ctx, base+"/git/trees/"+commit.Commit.Tree.SHA+"?recursive=1", true, &recursive); err != nil {
		return err
	}
	remaining := maxFiles
	if recursive.Truncated {
		if err := c.walk(ctx, base, repo, revision, commit.Commit.Tree.SHA, "", extensions, &remaining, 0); err != nil {
			return err
		}
	} else if err := c.enqueue(ctx, repo, revision, "", recursive.Entries, extensions, &remaining); err != nil {
		return err
	}
	for range maxFiles {
		var name, blob string
		err := c.DB.QueryRowContext(ctx, "SELECT path,blob FROM github_queue WHERE repo=? AND revision=? AND done=0 ORDER BY path LIMIT 1", repo, revision).Scan(&name, &blob)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var digest string
		err = c.DB.QueryRowContext(ctx, "SELECT digest FROM origins WHERE blob=? LIMIT 1", blob).Scan(&digest)
		if err == nil {
			_, err = c.DB.ExecContext(ctx, `INSERT INTO origins VALUES(?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, repo, revision, name, blob, digest, policy.License.ID, time.Now().UTC().Format(time.RFC3339Nano))
		} else if errors.Is(err, sql.ErrNoRows) {
			var object struct {
				SHA, Encoding string
				Content       []byte
			}
			if err = c.get(ctx, base+"/git/blobs/"+blob, false, &object); err != nil {
				return err
			}
			h := sha1.New()
			fmt.Fprintf(h, "blob %d\x00", len(object.Content))
			h.Write(object.Content)
			if object.SHA != blob || object.Encoding != "base64" || fmt.Sprintf("%x", h.Sum(nil)) != blob {
				return errors.New("GitHub blob identity mismatch")
			}
			err = collector.Save(ctx, c.DB, collector.Source{Repo: repo, Revision: revision, Path: name, Blob: blob, License: policy.License.ID, Content: object.Content})
		}
		if err != nil {
			return err
		}
		if _, err = c.DB.ExecContext(ctx, "UPDATE github_queue SET done=1 WHERE repo=? AND revision=? AND path=?", repo, revision, name); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) enqueue(ctx context.Context, repo, revision, prefix string, entries []entry, extensions []string, remaining *int) error {
	for _, e := range entries {
		if *remaining == 0 {
			break
		}
		if e.Type != "blob" || (e.Mode != "100644" && e.Mode != "100755") || !shaPattern.MatchString(e.SHA) {
			continue
		}
		name := prefix + e.Path
		if reason := collector.Eligible(name, e.Size, extensions); reason != "" {
			if err := storage.Count(ctx, c.DB, "github", reason); err != nil {
				return err
			}
			continue
		}
		if _, err := c.DB.ExecContext(ctx, "INSERT INTO github_queue(repo,revision,path,blob) VALUES(?,?,?,?) ON CONFLICT DO NOTHING", repo, revision, name, e.SHA); err != nil {
			return err
		}
		*remaining--
	}
	return nil
}

func (c *Client) walk(ctx context.Context, base, repo, revision, sha, prefix string, extensions []string, remaining *int, depth int) error {
	if depth > 32 || !shaPattern.MatchString(sha) {
		return errors.New("invalid GitHub subtree")
	}
	var t tree
	if err := c.get(ctx, base+"/git/trees/"+sha, true, &t); err != nil {
		return err
	}
	if t.Truncated {
		return errors.New("nonrecursive GitHub tree is truncated")
	}
	if err := c.enqueue(ctx, repo, revision, prefix, t.Entries, extensions, remaining); err != nil {
		return err
	}
	for _, e := range t.Entries {
		if *remaining == 0 {
			break
		}
		if e.Type == "tree" && collector.Eligible(prefix+e.Path+"/probe.go", 0, nil) == "" {
			if err := c.walk(ctx, base, repo, revision, e.SHA, prefix+e.Path+"/", extensions, remaining, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Client) get(ctx context.Context, path string, cache bool, output any) error {
	var etag string
	var body []byte
	if cache {
		err := c.DB.QueryRowContext(ctx, "SELECT etag,body FROM github_cache WHERE path=?", path).Scan(&etag, &body)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	limit := int64(8 * 1024 * 1024)
	if !cache {
		limit = 256 * 1024
	}
	for attempt := 0; attempt < 4; attempt++ {
		if c.Remaining <= 0 {
			return errors.New("GitHub run transfer limit reached")
		}
		req, err := http.NewRequestWithContext(ctx, "GET", c.BaseURL+path, nil)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("If-None-Match", etag)
		if c.Token != "" {
			req.Header.Set("Authorization", "Bearer "+c.Token)
		}
		var until int64
		err = c.DB.QueryRowContext(ctx, "SELECT until FROM provider_state WHERE key='github'").Scan(&until)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err = provider.Wait(ctx, time.Until(time.Unix(until, 0))); err != nil {
			return err
		}
		res, err := c.HTTP.Do(req)
		if err != nil {
			return errors.New("GitHub transport failed")
		}
		capacity := min(limit+1, c.Remaining)
		data, readErr := io.ReadAll(io.LimitReader(res.Body, capacity))
		res.Body.Close()
		c.Remaining -= int64(len(data))
		delay := provider.RetryAfter(res.Header, time.Now())
		if res.Header.Get("X-RateLimit-Remaining") == "0" {
			reset, _ := strconv.ParseInt(res.Header.Get("X-RateLimit-Reset"), 10, 64)
			delay = max(delay, time.Until(time.Unix(reset, 0)))
		}
		retry := res.StatusCode == 429 || (res.StatusCode == 403 && (delay > 0 || strings.Contains(strings.ToLower(string(data)), "secondary rate limit"))) || res.StatusCode >= 500
		if retry {
			base := time.Second << attempt
			if res.StatusCode < 500 {
				base *= 60
			}
			delay = max(delay, base+time.Duration(rand.Int64N(int64(time.Second))))
		}
		if delay > 0 {
			_, err = c.DB.ExecContext(ctx, `INSERT INTO provider_state VALUES('github',?) ON CONFLICT(key) DO UPDATE SET until=max(until,excluded.until)`, time.Now().Add(delay+time.Second).Unix())
			if err != nil {
				return err
			}
		}
		if retry {
			continue
		}
		if res.StatusCode == 304 {
			return json.Unmarshal(body, output)
		}
		if res.StatusCode != 200 {
			return fmt.Errorf("GitHub HTTP %d", res.StatusCode)
		}
		if readErr != nil || int64(len(data)) >= capacity {
			return errors.New("GitHub response exceeds limit or could not be read")
		}
		if err = json.Unmarshal(data, output); err != nil {
			return errors.New("invalid GitHub response")
		}
		if cache {
			_, err = c.DB.ExecContext(ctx, `INSERT INTO github_cache VALUES(?,?,?) ON CONFLICT(path) DO UPDATE SET etag=excluded.etag,body=excluded.body`, path, res.Header.Get("ETag"), data)
		}
		return err
	}
	return errors.New("GitHub retry limit reached")
}
