package dedup

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

const Permutations = 128
const Width = 8
const Threshold = 0.85
const ShingleSize = 5

var lexemes = regexp.MustCompile(`[\pL\pN_]+|[^\pL\pN_\s]`)

func shingles(code string) map[uint64]struct{} {
	tokens := lexemes.FindAllString(code, -1)
	result := make(map[uint64]struct{}, len(tokens))
	for i := ShingleSize; i <= len(tokens); i++ {
		hash := sha256.Sum256([]byte(strings.Join(tokens[i-ShingleSize:i], "\x00")))
		result[binary.LittleEndian.Uint64(hash[:8])] = struct{}{}
	}
	return result
}

func mixed(value uint64) uint64 {
	value = (value ^ (value >> 30)) * 0xbf58476d1ce4e5b9
	value = (value ^ (value >> 27)) * 0x94d049bb133111eb
	return value ^ (value >> 31)
}

func bands(set map[uint64]struct{}) []string {
	if len(set) < 8 {
		return nil
	}
	var signature [Permutations]uint64
	for i := range signature {
		signature[i] = math.MaxUint64
	}
	for shingle := range set {
		for i, previous := range signature {
			signature[i] = min(previous, mixed(shingle+uint64(i)*0x9e3779b97f4a7c15))
		}
	}
	var out []string
	for i := 0; i < len(signature); i += Width {
		key := strconv.Itoa(i/Width) + ":"
		for _, n := range signature[i : i+Width] {
			key += fmt.Sprintf("%016x", n)
		}
		out = append(out, key)
	}
	return out
}

func similarity(a, b map[uint64]struct{}) float64 {
	common := 0
	for token := range a {
		if _, exists := b[token]; exists {
			common++
		}
	}
	if common == 0 {
		return 0
	}
	return float64(common) / float64(len(a)+len(b)-common)
}

func Index(ctx context.Context, tx *sql.Tx, id, prefix, middle, suffix string) error {
	group := id
	set := shingles(prefix + middle + suffix)
	middleSet := shingles(middle)
	keys := bands(set)
	if _, err := tx.ExecContext(ctx, "INSERT INTO families VALUES(?,?)", id, id); err != nil {
		return err
	}
	if len(keys) == 0 {
		return nil
	}
	args := make([]any, 0, len(keys)+1)
	for _, key := range keys {
		args = append(args, key)
	}
	args = append(args, "")
	query := `SELECT s.id,s.prefix,s.truth,s.suffix,f.parent FROM samples s JOIN families f ON s.id=f.id
	WHERE s.id IN (SELECT id FROM bands WHERE band IN (` + strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",") + `))
	AND s.id>? ORDER BY s.id LIMIT 1`
	for {
		var candidate, p, m, s, parent string
		err := tx.QueryRowContext(ctx, query, args...).Scan(&candidate, &p, &m, &s, &parent)
		if err == sql.ErrNoRows {
			break
		}
		if err != nil {
			return err
		}
		args[len(args)-1] = candidate
		reason := "approximate_preserved"
		similarTarget := strings.TrimSpace(middle) == strings.TrimSpace(m) ||
			(len(middleSet) >= 8 && similarity(middleSet, shingles(m)) >= Threshold)
		if similarTarget && similarity(set, shingles(p+m+s)) >= Threshold {
			reason = "approximate_confirmed"
			next := min(group, parent)
			if _, err = tx.ExecContext(ctx, "UPDATE families SET parent=? WHERE parent=?", next, max(group, parent)); err != nil {
				return err
			}
			group = next
		}
		for _, counter := range []string{"approximate_candidate", reason} {
			if _, err = tx.ExecContext(ctx, `INSERT INTO counters VALUES('dedup',?,1)
				ON CONFLICT(stage,reason) DO UPDATE SET n=n+1`, counter); err != nil {
				return err
			}
		}
	}
	for _, key := range keys {
		if _, err := tx.ExecContext(ctx, "INSERT INTO bands VALUES(?,?)", key, id); err != nil {
			return err
		}
	}
	return nil
}
