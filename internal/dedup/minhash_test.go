package dedup

import (
	"slices"
	"strings"
	"testing"
)

func TestSimilarity(t *testing.T) {
	code := "export function handle(input, options) { return options.client.fetch(input).then(response => response.json()); }"
	original := shingles(code)
	same := shingles(strings.ReplaceAll(code, " ", "  "))
	if similarity(original, same) != 1 || !slices.Equal(bands(original), bands(same)) {
		t.Fatal("whitespace changed token similarity")
	}
	if similarity(original, shingles("while (true) { break; }")) >= Threshold {
		t.Fatal("unrelated code matched")
	}
	if len(bands(shingles("return a + b"))) > 0 {
		t.Fatal("indexed undersized context")
	}
}

func BenchmarkMinHash(b *testing.B) {
	code := strings.Repeat("func decode(input []byte) (int, error) { if len(input) == 0 { return 0, io.EOF }; return int(input[0]), nil }\n", 30)
	for b.Loop() {
		bands(shingles(code))
	}
}
