package extractor

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/smacker/go-tree-sitter"
	"lacuna/internal/syntax"

	"lacuna/internal/dedup"
	"lacuna/internal/domain"
	"lacuna/internal/tokenizer"
)

const Version = "fim-v1"

type Cut struct {
	Start, Stop int
	Category    string
	Budget      int
}

func Cuts(source string, count int) []Cut {
	if !utf8.ValidString(source) {
		return nil
	}
	starts := []int{0}
	for index, r := range source {
		if r == '\n' && index+1 < len(source) {
			starts = append(starts, index+1)
		}
	}
	hash := sha256.Sum256([]byte(source))
	offset := binary.LittleEndian.Uint64(hash[:8])
	var cuts []Cut
	if len(starts) < 3 && count > 0 {
		start := strings.IndexAny(source, "=(,[{") + 1
		stop := len(strings.TrimRight(source, "\r\n"))
		if start > 0 && stop > start && strings.TrimSpace(source[start:stop]) != "" {
			return []Cut{{start, stop, "short", 128}}
		}
	}
	for i := 0; i < count && len(starts) >= 3; i++ {
		n := 1 + int((offset+uint64(i)*7919)%uint64(len(starts)-2))
		start, end := starts[n], starts[n+1]
		category, budget := "short", 128
		switch rank := (offset + uint64(i)*37) % 100; {
		case rank >= 90:
			category, budget = "long", 512
			end = starts[min(n+12, len(starts)-1)]
		case rank >= 70:
			category, budget = "ast", 256
		case rank >= 30:
			category, budget = "block", 256
			end = starts[min(n+4, len(starts)-1)]
		default:
			line := source[start:end]
			if cursor := strings.IndexAny(line, "=(,[{"); cursor >= 0 && cursor+1 < len(line) {
				start += cursor + 1
			}
			end -= len(source[start:end]) - len(strings.TrimRight(source[start:end], "\r\n"))
		}
		if end <= start || strings.IndexFunc(source[start:end], func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) < 0 {
			continue
		}
		cut := Cut{start, end, category, budget}
		cuts = append(cuts, cut)
	}
	return cuts
}

func Run(ctx context.Context, db *sql.DB, perFile int, ref *tokenizer.Reference) error {
	var cursor string
	for {
		var digest, content, name, repo string
		err := db.QueryRowContext(ctx, `SELECT f.digest,f.content,o.path,coalesce(g.family,o.repo)
			FROM files f JOIN origins o ON f.digest=o.digest LEFT JOIN repo_groups g ON g.repo=o.repo
			WHERE f.digest>? AND NOT EXISTS (SELECT 1 FROM extraction e WHERE e.digest=f.digest)
			ORDER BY f.digest,o.repo,o.revision,o.path LIMIT 1`, cursor).Scan(&digest, &content, &name, &repo)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err = extract(ctx, db, digest, content, repo, path.Ext(name), perFile, ref); err != nil {
			return err
		}
		cursor = digest
	}
}

func split(repo string) string {
	hash := sha256.Sum256([]byte(repo))
	switch value := binary.LittleEndian.Uint64(hash[:8]) % 100; {
	case value < 85:
		return "train"
	case value < 95:
		return "validation"
	default:
		return "test"
	}
}

func extract(ctx context.Context, db *sql.DB, digest, source, repo, ext string, count int, ref *tokenizer.Reference) error {
	type sample struct {
		cut                    Cut
		prefix, middle, suffix string
		tokens                 int
	}
	var prepared []sample
	cuts := Cuts(source, count)
	for i, cut := range cuts {
		if cut.Category == "ast" {
			selected, err := astCut(ctx, ext, source, cut.Start)
			if err != nil {
				return err
			}
			cuts[i] = selected
		}
	}
	for _, cut := range cuts {
		if cut.Stop <= cut.Start {
			continue
		}
		p, m, s := source[:cut.Start], source[cut.Start:cut.Stop], source[cut.Stop:]
		window, err := ref.Prepare(tokenizer.Request{Prefix: p, Suffix: s, Completion: m, Budget: cut.Budget})
		if err != nil {
			return err
		}
		if window == nil {
			continue
		}
		if !strings.HasSuffix(p, window.Prefix) || !strings.HasPrefix(s, window.Suffix) || window.Tokens < 4 || window.Tokens > 2048 {
			return errors.New("invalid tokenizer window")
		}
		prepared = append(prepared, sample{cut, window.Prefix, m, window.Suffix, window.Tokens})
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, item := range prepared {
		cut, p, m, s := item.cut, item.prefix, item.middle, item.suffix
		lang := strings.TrimPrefix(ext, ".")
		canonical, err := json.Marshal([4]string{lang, p, s, m})
		if err != nil {
			return err
		}
		id := fmt.Sprintf("%x", sha256.Sum256(canonical))
		result, err := tx.ExecContext(ctx, `INSERT INTO samples
			(id,digest,lang,start,stop,category,prefix,suffix,truth,prompt,split,budget,tokens,tokenizer) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT DO NOTHING`, id, digest, lang, cut.Start, cut.Stop, cut.Category, p, s, m, domain.Prompt(p, s), split(repo), cut.Budget, item.tokens, ref.Revision)
		if err != nil {
			return err
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if changed != 0 {
			if err = dedup.Index(ctx, tx, id, p, m, s); err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO extraction VALUES(?,?) ON CONFLICT DO NOTHING", digest, Version); err != nil {
		return err
	}
	return tx.Commit()
}

func astCut(ctx context.Context, language, source string, cursor int) (Cut, error) {
	best := Cut{}
	distance := len(source)
	_, err := syntax.Visit(ctx, language, source, func(n *sitter.Node) {
		if n.IsMissing() || n.HasError() {
			return
		}
		switch n.Type() {
		case "call_expression", "call", "arguments", "argument_list", "member_expression", "selector_expression",
			"object", "array", "if_statement", "for_statement", "while_statement", "jsx_element",
			"try_statement", "function_declaration", "function_definition", "method_declaration",
			"type_alias_declaration", "interface_declaration", "composite_literal", "assignment_statement":
		default:
			return
		}
		start, end := int(n.StartByte()), int(n.EndByte())
		if start < 1 || end >= len(source) || end-start < 6 || end-start > 8192 {
			return
		}
		delta := max(start-cursor, cursor-start)
		if delta < distance {
			best = Cut{start, end, "ast", 256}
			distance = delta
		}
	})
	return best, err
}
