package collector

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"lacuna/internal/domain"
	"lacuna/internal/storage"
)

const MaxFile = 128 * 1024

type Source struct {
	Repo, Revision, Path, Blob, License string
	Content                             []byte
}

var extra = []string{".rs", ".zig"}
var extensions = []string{".ts", ".tsx", ".js", ".jsx", ".go", ".qml", ".prisma", ".sql", ".py"}
var ignored = []string{"node_modules", ".git", ".next", "dist", "build", ".venv", "__pycache__", ".turbo", ".cache", "target", "vendor"}
var spdx = regexp.MustCompile(`(?im)SPDX-License-Identifier:[ \t]*([a-z0-9.+-]+)`)

var credential = regexp.MustCompile(`(?im)-----BEGIN [A-Z ]*PRIVATE KEY-----|\b(?:gh[pousr]_[a-z0-9]{25,}|github_pat_[a-z0-9_]{30,}|nvapi-[a-z0-9_-]{20,}|AKIA[A-Z0-9]{16})\b|(?:password|api[_-]?key|client[_-]?secret|access[_-]?token)\s*[:=]\s*["'][^"'\r\n]{8,}["']`)

func Eligible(name string, size int64, enabled []string) string {
	for _, part := range strings.Split(strings.ToLower(name), "/") {
		if slices.Contains(ignored, part) {
			return "ignored_directory"
		}
	}
	base := strings.ToLower(path.Base(name))
	ext := path.Ext(base)
	switch {
	case strings.Contains(base, ".min.") || strings.Contains(base, ".bundle.") || strings.Contains(base, ".generated.") || strings.HasSuffix(base, ".gen.go"):
		return "generated_name"
	case base == ".env" || strings.HasPrefix(base, ".env.") || strings.Contains(base, "credential"):
		return "credential_path"
	case strings.Contains(base, "lock."):
		return "lockfile"
	case !slices.Contains(extensions, ext) && !(slices.Contains(extra, ext) && slices.Contains(enabled, ext)):
		return "extension"
	case size > MaxFile:
		return "file_size"
	}
	return ""
}

func Save(ctx context.Context, db *sql.DB, src Source) error {
	header := strings.ToLower(string(src.Content[:min(len(src.Content), 4096)]))
	var reason string
	switch {
	case src.License == "":
		reason = "license_unknown"
	case hasConflictingLicense(src.Content, src.License):
		reason = "license_conflict"
	case len(src.Content) > MaxFile:
		reason = "file_size"
	case !utf8.Valid(src.Content) || strings.ContainsRune(string(src.Content), 0):
		reason = "binary_or_invalid_utf8"
	case credential.Match(src.Content):
		reason = "credential_pattern"
	case strings.Contains(header, "do not edit") && strings.Contains(header, "generated"):
		reason = "generated_content"
	case domain.Reserved(string(src.Content)):
		reason = "reserved_marker"
	case len(strings.TrimSpace(string(src.Content))) < 12:
		reason = "insufficient_content"
	}
	if reason != "" {
		return storage.Count(ctx, db, "collect", reason)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(src.Content))
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO files VALUES(?,?) ON CONFLICT DO NOTHING", digest, string(src.Content)); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO origins VALUES(?,?,?,?,?,?,?) ON CONFLICT DO NOTHING",
		src.Repo, src.Revision, src.Path, src.Blob, digest, src.License, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		return err
	}
	return tx.Commit()
}

func hasConflictingLicense(content []byte, license string) bool {
	for _, line := range strings.Split(string(content), "\n") {
		if match := spdx.FindStringSubmatch(line); len(match) > 1 {
			// Complex expressions require an explicit per-file policy.
			if !strings.EqualFold(match[1], license) || strings.Contains(line, " AND ") ||
				strings.Contains(line, " OR ") || strings.Contains(line, " WITH ") {
				return true
			}
		}
	}
	return false
}

func RegisterGroup(ctx context.Context, db *sql.DB, repo, family string) error {
	if family == "" {
		family = repo
	}
	_, err := db.ExecContext(ctx, "INSERT INTO repo_groups VALUES(?,?) ON CONFLICT DO NOTHING", repo, family)
	if err != nil {
		return err
	}
	var persisted string
	if err = db.QueryRowContext(ctx, "SELECT family FROM repo_groups WHERE repo=?", repo).Scan(&persisted); err != nil {
		return err
	}
	if persisted != family {
		return errors.New("repository group cannot change after collection")
	}
	return nil
}
