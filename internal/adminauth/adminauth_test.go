package adminauth

import (
	"strings"
	"testing"
)

func TestCheckTokenAppliesTheLengthRule(t *testing.T) {
	short := strings.Repeat("x", MinTokenLength-1)
	for _, token := range []string{"", short, "  " + short + "  "} {
		if err := CheckToken(token); err == nil {
			t.Fatalf("CheckToken(%q) accepted a token shorter than %d characters", token, MinTokenLength)
		}
	}
	if err := CheckToken(" " + strings.Repeat("x", MinTokenLength) + "\n"); err != nil {
		t.Fatalf("a token of exactly %d characters was rejected: %v", MinTokenLength, err)
	}
}

// Browsers send header values as Latin-1 bytes and refuse other characters,
// so a token outside visible ASCII could never sign in to the UI. Counting
// ASCII also makes the length rule count characters, not bytes.
func TestCheckTokenAcceptsOnlyVisibleASCII(t *testing.T) {
	long := strings.Repeat("x", MinTokenLength)
	for name, token := range map[string]string{
		"multibyte":        "密码密码密码", // 18 bytes, 6 characters
		"latin-1":          "pässwörd-sehr-lang-12",
		"zero-width space": long + "\u200b",
		"inner space":      "inner space-" + long,
		"inner tab":        "inner\ttab-" + long,
		"control":          long + "\x7f",
	} {
		if err := CheckToken(token); err == nil {
			t.Errorf("CheckToken accepted a token with a %s", name)
		}
	}
	if err := CheckToken("!~" + long); err != nil {
		t.Fatalf("a visible ASCII token was rejected: %v", err)
	}
}
