package local

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"lacuna/internal/collector"
	"lacuna/internal/storage"
)

func Collect(ctx context.Context, db *sql.DB, directory, repo, license, group string, enabled []string) error {
	if repo == "" || license == "" {
		return errors.New("local collection requires an explicit repository identity and verified license")
	}
	if err := collector.RegisterGroup(ctx, db, repo, group); err != nil {
		return err
	}
	root, err := git(ctx, directory, "rev-parse", "--show-toplevel")
	if err != nil {
		return err
	}
	revision, err := git(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	tree, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer tree.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", root, "ls-files", "-z")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	scanner := bufio.NewScanner(out)
	scanner.Split(splitNUL)
	format, err := git(ctx, root, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	for scanner.Scan() {
		name := scanner.Text()
		if reason := collector.Eligible(filepath.ToSlash(name), 0, enabled); reason != "" {
			if err = storage.Count(ctx, db, "collect", reason); err != nil {
				return err
			}
			continue
		}
		src, reason := read(tree, name, repo, "worktree@"+revision, license, format)
		if reason != "" {
			err = storage.Count(ctx, db, "collect", reason)
		} else {
			err = collector.Save(ctx, db, src)
		}
		if err != nil {
			return err
		}
	}
	if err = scanner.Err(); err != nil {
		return err
	}
	return cmd.Wait()
}

func git(ctx context.Context, root string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...).Output()
	return strings.TrimSuffix(string(out), "\n"), err
}

func read(root *os.Root, name, repo, revision, license, format string) (collector.Source, string) {
	var src collector.Source
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() {
		return src, "not_regular_or_outside_root"
	}
	if before.Size() > collector.MaxFile {
		return src, "file_size"
	}
	f, err := root.Open(name)
	if err != nil {
		return src, "unreadable"
	}
	defer f.Close()
	after, err := f.Stat()
	if err != nil || !os.SameFile(before, after) {
		return src, "file_changed"
	}
	data, err := io.ReadAll(io.LimitReader(f, collector.MaxFile+1))
	if err != nil {
		return src, "unreadable"
	}
	if len(data) > collector.MaxFile {
		return src, "file_size"
	}
	hash := sha1.New()
	if format == "sha256" {
		hash = sha256.New()
	}
	fmt.Fprintf(hash, "blob %d\x00", len(data))
	hash.Write(data)
	return collector.Source{Repo: repo, Revision: revision, Path: name, Blob: fmt.Sprintf("%x", hash.Sum(nil)), License: license, Content: data}, ""
}

func splitNUL(data []byte, atEOF bool) (int, []byte, error) {
	if index := bytes.IndexByte(data, 0); index >= 0 {
		return index + 1, data[:index], nil
	}
	if atEOF && len(data) > 0 {
		return 0, nil, errors.New("unterminated git path")
	}
	return 0, nil, nil
}
