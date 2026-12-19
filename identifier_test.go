package intake

import "testing"

func TestMaskedSSN(t *testing.T) {
	for in, want := range map[string]string{
		"012345678":   "***-**-5678",
		"012-34-5678": "***-**-5678",
		"12-3456789":  "***-**-6789",
		"123":         "***-**-****",
		"":            "***-**-****",
	} {
		if got := maskedSSN(in); got != want {
			t.Errorf("maskedSSN(%q) = %q, want %q", in, got, want)
		}
	}
}
