package quality

import (
	"strings"
	"unicode/utf8"

	"lacuna/internal/domain"
)

func Structural(content, prefix, suffix string) (string, string) {
	if !utf8.ValidString(content) || strings.ContainsRune(content, 0) {
		return content, "invalid_utf8"
	}
	if strings.HasPrefix(content, "```") {
		open, rest, ok := strings.Cut(content, "\n")
		tag := strings.TrimSuffix(open[3:], "\r")
		end := strings.TrimSuffix(strings.TrimSuffix(rest, "\n"), "\r")
		if ok && !strings.ContainsAny(tag, " ``\t") && strings.HasSuffix(end, "\n```") {
			content = strings.TrimSuffix(end, "```")
		}
	}
	clean := strings.TrimSpace(content)
	switch {
	case clean == "":
		return content, "empty"
	case domain.Reserved(content) || strings.Contains(content, "```"):
		return content, "embedded_delimiter"
	case strings.Contains(content, "<think>") || strings.Contains(content, "</think>"):
		return content, "reasoning"
	case strings.HasPrefix(strings.ToLower(clean), "here is ") || strings.HasPrefix(strings.ToLower(clean), "the missing code"):
		return content, "explanation"
	case len(prefix) >= 32 && strings.Contains(content, prefix), len(suffix) >= 32 && strings.Contains(content, suffix):
		return content, "duplicated_context"
	}
	return content, ""
}
