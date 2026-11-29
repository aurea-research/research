package syntax

import (
	"context"
	"strings"

	sitter "github.com/smacker/go-tree-sitter"
	"github.com/smacker/go-tree-sitter/golang"
	"github.com/smacker/go-tree-sitter/javascript"
	"github.com/smacker/go-tree-sitter/python"
	"github.com/smacker/go-tree-sitter/rust"
	"github.com/smacker/go-tree-sitter/sql"
	"github.com/smacker/go-tree-sitter/typescript/tsx"
	"github.com/smacker/go-tree-sitter/typescript/typescript"
)

func Language(name string) *sitter.Language {
	switch strings.TrimPrefix(name, ".") {
	case "go":
		return golang.GetLanguage()
	case "ts":
		return typescript.GetLanguage()
	case "tsx":
		return tsx.GetLanguage()
	case "js", "jsx":
		return javascript.GetLanguage()
	case "py":
		return python.GetLanguage()
	case "rs":
		return rust.GetLanguage()
	case "sql":
		return sql.GetLanguage()
	default:
		return nil
	}
}

func Visit(ctx context.Context, lang, source string, visit func(*sitter.Node)) (bool, error) {
	grammar := Language(lang)
	if grammar == nil {
		return false, nil
	}
	parser := sitter.NewParser()
	defer parser.Close()
	parser.SetLanguage(grammar)
	tree, err := parser.ParseCtx(ctx, nil, []byte(source))
	if err != nil {
		return true, err
	}
	defer tree.Close()
	cursor := sitter.NewTreeCursor(tree.RootNode())
	defer cursor.Close()
	for {
		if err := ctx.Err(); err != nil {
			return true, err
		}
		visit(cursor.CurrentNode())
		if cursor.GoToFirstChild() {
			continue
		}
		for !cursor.GoToNextSibling() {
			if !cursor.GoToParent() {
				return true, nil
			}
		}
	}
}
