package quality

import (
	"context"
	"strings"
	"testing"
)

func TestStructureAndSyntax(t *testing.T) {
	for _, pair := range [][2]string{{"", "empty"}, {"<think>trace</think>", "reasoning"}, {"here is the answer", "explanation"}, {"<|fim_middle|>", "embedded_delimiter"}} {
		if _, reason := Structural(pair[0], "", ""); reason != pair[1] {
			t.Fatalf("%q classified as %q", pair[0], reason)
		}
	}
	want := "\treturn 1\r\n"
	if got, reason := Structural("```go\r\n"+want+"```\r\n", "", ""); got != want || reason != "" {
		t.Fatalf("fence changed whitespace: %q", got)
	}
	source := "package p\nfunc f() int { return 1 }\n"
	at := strings.Index(source, "return")
	if state, _ := Syntax(context.Background(), "go", source, at, at+len("return 1"), "return 2"); state != "accepted_syntax" {
		t.Fatal(state)
	}
	if state, _ := Syntax(context.Background(), "go", source, at, at+len("return 1"), "return )"); state != "rejected" {
		t.Fatal(state)
	}
}
