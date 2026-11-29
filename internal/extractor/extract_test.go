package extractor

import (
	"testing"
	"unicode/utf8"
)

func FuzzCuts(f *testing.F) {
	f.Add("package p\r\nfunc café() {\r\n\tx := \"ç\"\r\n\tprintln(x)\r\n}\r\n")
	f.Fuzz(func(t *testing.T, source string) {
		for _, c := range Cuts(source, 10) {
			prefix, middle, suffix := source[:c.Start], source[c.Start:c.Stop], source[c.Stop:]
			if !utf8.ValidString(prefix) || !utf8.ValidString(middle) || !utf8.ValidString(suffix) || prefix+middle+suffix != source || middle == "" {
				t.Fatal("invalid cut")
			}
		}
	})
}
