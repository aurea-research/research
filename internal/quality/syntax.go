package quality

import (
	"context"
	"slices"

	sitter "github.com/smacker/go-tree-sitter"

	"lacuna/internal/syntax"
)

type parseError struct {
	start, end uint32
	kind       string
}

func Syntax(ctx context.Context, language, source string, start, end int, replacement string) (string, string) {
	var before, after []parseError
	check := func(dst *[]parseError) func(*sitter.Node) {
		return func(n *sitter.Node) {
			if n.Type() == "ERROR" || n.IsMissing() {
				*dst = append(*dst, parseError{n.StartByte(), n.EndByte(), n.Type()})
			}
		}
	}
	supported, err := syntax.Visit(ctx, language, source, check(&before))
	if !supported || err != nil {
		return "accepted_structural", "syntax_unverified"
	}
	_, err = syntax.Visit(ctx, language, source[:start]+replacement+source[end:], check(&after))
	if err != nil {
		return "accepted_structural", "syntax_unverified"
	}
	delta := len(replacement) - (end - start)
	for _, issue := range after {
		original := issue
		if int(issue.start) >= start+len(replacement) {
			original.start = uint32(int(issue.start) - delta)
			original.end = uint32(int(issue.end) - delta)
		}
		if !slices.Contains(before, original) {
			return "rejected", "new_syntax_errors"
		}
	}
	if len(after) > 0 {
		return "accepted_structural", "source_contains_syntax_errors"
	}
	return "accepted_syntax", "functional_unverified"
}
