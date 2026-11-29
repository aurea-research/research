package migration

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"

	"lacuna/internal/domain"
	"lacuna/internal/quality"
)

type Counts struct {
	Found     int `json:"found"`
	Imported  int `json:"imported"`
	Existing  int `json:"existing"`
	Invalid   int `json:"invalid"`
	Duplicate int `json:"duplicate"`
	Missing   int `json:"missing_metadata"`
	Review    int `json:"review"`
}

type record struct {
	ID           string
	Prompt       string
	Lang         *string
	Completion   *string
	Teacher      *string
	Provider     *string
	Model        *string
	Worker       *string
	FinishReason *string `json:"finish_reason"`
}

func Import(ctx context.Context, db *sql.DB, dir string) (map[string]Counts, error) {
	result := map[string]Counts{}
	names := []string{"seeds.jsonl", "eval_holdout.jsonl", "dataset_nvidia_distill.jsonl"}
	files := make([]*os.File, 0, len(names))
	for _, name := range names {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return result, err
		}
		defer f.Close()
		files = append(files, f)
	}
	for i, f := range files {
		count, err := importFile(ctx, db, names[i], f)
		result[names[i]] = count
		if err != nil {
			return result, err
		}
	}
	return result, nil
}

func importFile(ctx context.Context, db *sql.DB, source string, reader io.Reader) (count Counts, err error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var tx *sql.Tx
	var insert *sql.Stmt
	var duplicate *sql.Stmt
	defer func() {
		if tx != nil {
			tx.Rollback()
		}
	}()
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		if tx == nil {
			tx, err = db.BeginTx(ctx, nil)
			if err != nil {
				return count, err
			}
			insert, err = tx.PrepareContext(ctx, `INSERT INTO legacy VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
				ON CONFLICT(source,id,digest) DO NOTHING`)
			if err != nil {
				return count, err
			}
			duplicate, err = tx.PrepareContext(ctx, `SELECT EXISTS(SELECT 1 FROM legacy WHERE source=? AND id=?)`)
			if err != nil {
				return count, err
			}
		}
		if err := consume(ctx, insert, duplicate, source, scanner.Bytes(), &count); err != nil {
			return count, err
		}
		if count.Found%512 == 0 {
			if err := tx.Commit(); err != nil {
				return count, err
			}
			tx = nil
		}
	}
	if err := scanner.Err(); err != nil {
		return count, fmt.Errorf("%s near record %d: %w", source, count.Found+1, err)
	}
	if tx != nil {
		return count, tx.Commit()
	}
	return count, nil
}

func consume(ctx context.Context, insert, duplicate *sql.Stmt, source string, line []byte, count *Counts) error {
	count.Found++
	var item record
	if !utf8.Valid(line) || json.Unmarshal(line, &item) != nil || item.ID == "" || item.Prompt == "" {
		count.Invalid++
		return nil
	}
	prefix, suffix, ok := domain.ParsePrompt(item.Prompt)
	var p, s, truth, split, reason *string
	state := "unverifiable"
	if ok {
		p, s = &prefix, &suffix
	} else {
		msg := "invalid_prompt"
		reason = &msg
	}
	switch source {
	case "seeds.jsonl":
		value := "train"
		split = &value
	case "eval_holdout.jsonl":
		value := "legacy_holdout"
		split = &value
		truth = item.Completion
	case "dataset_nvidia_distill.jsonl":
		if item.Completion != nil {
			_, failure := quality.Structural(*item.Completion, prefix, suffix)
			switch {
			case item.FinishReason != nil && *item.FinishReason == "length":
				state = "truncated"
			case failure != "":
				state, reason = "rejected", &failure
			default:
				if reason == nil {
					value := "legacy_validation_incomplete"
					reason = &value
				}
			}
		}
	}
	if truth == nil || item.Lang == nil || (source == "dataset_nvidia_distill.jsonl" && item.FinishReason == nil) {
		count.Missing++
	}
	if !ok || state == "rejected" || source == "dataset_nvidia_distill.jsonl" || (source == "eval_holdout.jsonl" && truth == nil) {
		count.Review++
	}
	var seen bool
	if err := duplicate.QueryRowContext(ctx, source, item.ID).Scan(&seen); err != nil {
		return err
	}
	hash := sha256.Sum256(line)
	result, err := insert.ExecContext(ctx, source, item.ID, hex.EncodeToString(hash[:]), line,
		item.Lang, item.Prompt, p, s, truth, item.Completion, item.Teacher, item.Provider, item.Model, item.Worker, item.FinishReason, split, state, reason)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	switch {
	case n == 0:
		count.Existing++
	case seen:
		count.Duplicate++
		count.Imported++
	default:
		count.Imported++
	}
	return nil
}
