package domain

import "testing"

func FuzzPrompt(f *testing.F) {
	f.Add("  português\r\n", "\n\t}", "x := 1")
	f.Fuzz(func(t *testing.T, prefix, suffix, middle string) {
		encoded := Prompt(prefix, suffix)
		p, s, ok := ParsePrompt(encoded)
		if Reserved(prefix) || Reserved(suffix) {
			if ok {
				t.Fatal("accepted embedded marker")
			}
			return
		}
		if !ok || p+middle+s != prefix+middle+suffix {
			t.Fatal("context did not round trip")
		}
	})
}
