package domain

import "strings"

const (
	Prefix = "<|fim_prefix|>"
	Suffix = "<|fim_suffix|>"
	Middle = "<|fim_middle|>"
)

func Reserved(s string) bool {
	for _, marker := range []string{Prefix, Suffix, Middle, "<|fim_pad|>", "<|endoftext|>", "<|im_start|>", "<|im_end|>", "<|file_sep|>", "<|repo_name|>"} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func Prompt(prefix, suffix string) string { return Prefix + prefix + Suffix + suffix + Middle }

func ParsePrompt(prompt string) (prefix, suffix string, ok bool) {
	body, start := strings.CutPrefix(prompt, Prefix)
	body, end := strings.CutSuffix(body, Middle)
	prefix, suffix, split := strings.Cut(body, Suffix)
	return prefix, suffix, start && end && split && !Reserved(prefix) && !Reserved(suffix)
}
