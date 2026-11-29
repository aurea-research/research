package export

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/parquet-go/parquet-go"
	"golang.org/x/sys/unix"

	"lacuna/internal/storage"
)

type Row struct {
	Group       string `json:"provenance_group" parquet:"provenance_group"`
	ID          string `json:"id" parquet:"id"`
	Lang        string `json:"lang" parquet:"lang"`
	Category    string `json:"category" parquet:"category"`
	Prefix      string `json:"prefix" parquet:"prefix"`
	Suffix      string `json:"suffix" parquet:"suffix"`
	GroundTruth string `json:"ground_truth" parquet:"ground_truth"`
	Prompt      string `json:"prompt" parquet:"prompt"`
	Completion  string `json:"completion" parquet:"completion"`
	Source      string `json:"source" parquet:"source"`
	Quality     string `json:"quality" parquet:"quality"`
	ValidEnd    bool   `json:"valid_end" parquet:"valid_end"`
	Split       string `json:"split" parquet:"split"`
	Tokens      int64  `json:"original_tokens" parquet:"original_tokens"`
	TokenBudget int64  `json:"completion_budget" parquet:"completion_budget"`
	Tokenizer   string `json:"tokenizer_revision" parquet:"tokenizer_revision"`
	Digest      string `json:"sha256" parquet:"sha256"`
	Repo        string `json:"repo" parquet:"repo"`
	Revision    string `json:"revision" parquet:"revision"`
	Path        string `json:"path" parquet:"path"`
	Blob        string `json:"blob" parquet:"blob"`
	License     string `json:"license" parquet:"license"`
	Collected   string `json:"collected" parquet:"collected"`
	Extractor   string `json:"extractor" parquet:"extractor"`
	Family      string `json:"family" parquet:"family"`
	Teacher     string `json:"teacher,omitempty" parquet:"teacher"`
}

const TargetShardBytes = 64 * 1024 * 1024

type shard struct {
	Name   string `json:"name"`
	SHA256 string `json:"sha256"`
	Rows   int    `json:"rows"`
	Bytes  int64  `json:"bytes"`
}

type Manifest struct {
	Compression      string                    `json:"compression,omitempty"`
	TargetShardBytes int64                     `json:"target_shard_bytes,omitempty"`
	Schema           int                       `json:"schema"`
	Strategy         string                    `json:"strategy"`
	Format           string                    `json:"format"`
	TargetDistilled  int                       `json:"target_distilled_percent"`
	Created          string                    `json:"created_utc"`
	Count            int                       `json:"count"`
	Shards           []shard                   `json:"shards"`
	Distribution     map[string]map[string]int `json:"distribution"`
	Weights          map[string]int            `json:"sampling_weights"`
}

func Run(ctx context.Context, db *sql.DB, target, format, strategy string, shardSize, distilledPct int) (Manifest, error) {
	manifest := Manifest{Schema: 1, Strategy: strategy, Format: format, TargetDistilled: distilledPct, Created: time.Now().UTC().Format(time.RFC3339Nano), Distribution: map[string]map[string]int{}, Weights: map[string]int{"short": 30, "block": 40, "ast": 20, "long": 10}}
	if format == "parquet" {
		manifest.Compression = "zstd"
		manifest.TargetShardBytes = TargetShardBytes
	}
	if format == "jsonl" && shardSize == 0 {
		shardSize = 10000
	}
	staging, err := os.MkdirTemp(filepath.Dir(target), ".pipeline-export-")
	if err != nil {
		return manifest, err
	}
	defer os.RemoveAll(staging)
	txn, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return manifest, err
	}
	defer txn.Rollback()
	var originals, approved int
	query := ` FROM samples s LEFT JOIN results r ON s.id=r.id WHERE s.split='train' AND s.tokens IS NOT NULL AND ` + storage.Eligible
	err = txn.QueryRowContext(ctx, "SELECT count(*),count(CASE WHEN r.quality IN ('accepted_syntax','accepted_functional') AND r.finish='stop' THEN 1 END)"+query).Scan(&originals, &approved)
	if err != nil {
		return manifest, err
	}
	flags := strategy == "hybrid"
	var syntheticCap, originalCap int
	switch strategy {
	case "original":
		originalCap = originals
	case "distilled":
		syntheticCap = approved
	case "hybrid":
		syntheticCap = min(approved, originals*distilledPct/100)
		originalCap = syntheticCap * (100 - distilledPct) / distilledPct
		if syntheticCap == 0 || originalCap == 0 {
			return manifest, errors.New("insufficient approved training examples for hybrid target")
		}
	default:
		return manifest, errors.New("unknown export strategy")
	}
	if originalCap+syntheticCap == 0 {
		return manifest, errors.New("no eligible training examples")
	}
	var output *outputShard
	defer func() {
		if output != nil {
			output.file.Close()
		}
	}()
	needClose := func() error {
		if output == nil {
			return nil
		}
		data, err := output.close()
		if err != nil {
			return err
		}
		output = nil
		manifest.Shards = append(manifest.Shards, data)
		return nil
	}
	for _, split := range []string{"train", "validation", "test"} {
		if err = needClose(); err != nil {
			return manifest, err
		}
		rows, err := txn.QueryContext(ctx, `SELECT s.id,s.lang,s.category,s.prefix,s.suffix,s.truth,s.prompt,s.split,s.tokens,s.budget,s.tokenizer,s.digest,
			o.repo,o.revision,o.path,o.blob,o.license,o.collected,e.version,f.parent,
			CASE WHEN r.quality IN ('accepted_syntax','accepted_functional') AND r.finish='stop' THEN r.completion END,
			coalesce(r.quality,''),coalesce(r.model,''),coalesce(g.family,o.repo)
			FROM samples s JOIN families f ON f.id=s.id JOIN extraction e ON e.digest=s.digest
			JOIN origins o ON (o.repo,o.revision,o.path,o.digest)=(SELECT repo,revision,path,digest FROM origins WHERE digest=s.digest ORDER BY repo,revision,path LIMIT 1)
			LEFT JOIN results r ON s.id=r.id LEFT JOIN repo_groups g ON g.repo=o.repo
			WHERE s.split=? AND s.tokens IS NOT NULL AND `+storage.Eligible+`
			ORDER BY CASE WHEN ? AND r.quality IN ('accepted_syntax','accepted_functional') AND r.finish='stop' THEN 0 ELSE 1 END,s.id`, split, flags)
		if err != nil {
			return manifest, err
		}
		writeErr := func() error {
			defer rows.Close()
			for rows.Next() {
				var row Row
				var distilled sql.NullString
				var resultQuality, resultModel string
				if err := rows.Scan(&row.ID, &row.Lang, &row.Category, &row.Prefix, &row.Suffix, &row.GroundTruth, &row.Prompt, &row.Split, &row.Tokens, &row.TokenBudget, &row.Tokenizer, &row.Digest, &row.Repo, &row.Revision, &row.Path, &row.Blob, &row.License, &row.Collected, &row.Extractor, &row.Family, &distilled, &resultQuality, &resultModel, &row.Group); err != nil {
					return err
				}
				row.Source, row.Quality, row.Completion, row.ValidEnd = "original", "original", row.GroundTruth, true
				if split == "train" {
					if syntheticCap > 0 && distilled.Valid {
						row.Source, row.Quality, row.Completion, row.Teacher = "distilled", resultQuality, distilled.String, resultModel
						syntheticCap--
					} else {
						if originalCap == 0 {
							continue
						}
						originalCap--
					}
				}
				if output == nil {
					name := fmt.Sprintf("%s-%06d.%s", split, len(manifest.Shards)+1, format)
					output, err = openShard(staging, name, format)
					if err != nil {
						return err
					}
				}
				if err := output.write(row); err != nil {
					return err
				}
				manifest.Count++
				for _, pair := range [][2]string{{"language", row.Lang}, {"source", row.Source}, {"repo", row.Repo}, {"license", row.License}, {"split", row.Split}, {"quality", row.Quality}, {"category", row.Category}, {"original_sequence_tokens", fmt.Sprintf("%d-%d", (row.Tokens/128)*128, (row.Tokens/128)*128+127)}} {
					if manifest.Distribution[pair[0]] == nil {
						manifest.Distribution[pair[0]] = map[string]int{}
					}
					manifest.Distribution[pair[0]][pair[1]]++
				}
				if (shardSize > 0 && output.rows >= shardSize) || output.size >= TargetShardBytes {
					if err := needClose(); err != nil {
						return err
					}
				}
			}
			return rows.Err()
		}()
		if writeErr != nil {
			return manifest, writeErr
		}
	}
	if err = needClose(); err != nil {
		return manifest, err
	}
	if err = txn.Commit(); err != nil {
		return manifest, err
	}
	sort.Slice(manifest.Shards, func(i, j int) bool { return manifest.Shards[i].Name < manifest.Shards[j].Name })
	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return manifest, err
	}
	mf, err := os.OpenFile(filepath.Join(staging, "manifest.json"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0400)
	if err != nil {
		return manifest, err
	}
	_, writeErr := mf.Write(append(data, '\n'))
	if err = errors.Join(writeErr, mf.Sync(), mf.Close()); err != nil {
		return manifest, err
	}
	if err = syncDir(staging); err != nil {
		return manifest, err
	}
	if err = unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, target, unix.RENAME_NOREPLACE); err != nil {
		return manifest, err
	}
	return manifest, syncDir(filepath.Dir(target))
}

type outputShard struct {
	file    *os.File
	buffer  *bufio.Writer
	encoder *json.Encoder
	parquet *parquet.GenericWriter[Row]
	rows    int
	size    int64
}

func openShard(dir, name, format string) (*outputShard, error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	shard := &outputShard{file: f, buffer: bufio.NewWriterSize(f, 128*1024)}
	switch format {
	case "jsonl":
		shard.encoder = json.NewEncoder(shard.buffer)
	case "parquet":
		shard.parquet = parquet.NewGenericWriter[Row](shard.buffer, parquet.MaxRowsPerRowGroup(512), parquet.Compression(&parquet.Zstd))
	default:
		f.Close()
		return nil, errors.New("unsupported export format")
	}
	return shard, nil
}

func (s *outputShard) write(row Row) error {
	s.rows++
	if s.encoder != nil {
		return s.encoder.Encode(row)
	}
	if _, err := s.parquet.Write([]Row{row}); err != nil {
		return err
	}
	if s.rows%512 == 0 {
		if err := s.parquet.Flush(); err != nil {
			return err
		}
		if err := s.buffer.Flush(); err != nil {
			return err
		}
		info, err := s.file.Stat()
		if err != nil {
			return err
		}
		s.size = info.Size()
	}
	return nil
}

func (s *outputShard) close() (shard, error) {
	defer s.file.Close()
	var result shard
	if s.parquet != nil {
		if err := s.parquet.Close(); err != nil {
			return result, err
		}
	}
	if err := s.buffer.Flush(); err != nil {
		return result, err
	}
	if err := s.file.Chmod(0400); err != nil {
		return result, err
	}
	if err := s.file.Sync(); err != nil {
		return result, err
	}
	if err := s.file.Close(); err != nil {
		return result, err
	}
	f, err := os.Open(s.file.Name())
	if err != nil {
		return result, err
	}
	defer f.Close()
	hash := sha256.New()
	if _, err = io.Copy(hash, f); err != nil {
		return result, err
	}
	info, err := f.Stat()
	if err != nil {
		return result, err
	}
	return shard{filepath.Base(f.Name()), hex.EncodeToString(hash.Sum(nil)), s.rows, info.Size()}, nil
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
