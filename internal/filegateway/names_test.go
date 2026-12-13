package filegateway

import "testing"

func TestValidNameDotfiles(t *testing.T) {
	for _, n := range []string{".env", ".config.json", "a:b?.txt", "report (1).pdf"} {
		if !validName(n) {
			t.Errorf("validName(%q) = false, want true", n)
		}
	}
	for _, n := range []string{"", ".", "..", ".git", ".GIT", "a/b", `a\b`, " a", "a ", "a\tb",
		"a\u202eb", "a\u2028b", "a\x00b", "\xff", string(make([]byte, 256))} {
		if validName(n) {
			t.Errorf("validName(%q) = true, want false", n)
		}
	}
}

func TestExtAllowedDotfile(t *testing.T) {
	exts := []string{".env", ".txt"}
	for _, n := range []string{".env", ".ENV", "prod.env", "notes.txt", ".txt"} {
		if !extAllowed(n, exts) {
			t.Errorf("extAllowed(%q) = false, want true", n)
		}
	}
	for _, n := range []string{"env", "x.envx", ".env.local", "a.csv"} {
		if extAllowed(n, exts) {
			t.Errorf("extAllowed(%q) = true, want false", n)
		}
	}
	if !extAllowed("anything", nil) {
		t.Error("extAllowed with no extensions = false, want true")
	}
}

func TestProductionTTL(t *testing.T) {
	l := productionLimits()
	if l.defaultTTLHours != 336 || l.maxTTLHours != 336 || l.maxSensitiveHours != 24 {
		t.Errorf("TTL hours = default %d, max %d, sensitive %d; want 336, 336, 24",
			l.defaultTTLHours, l.maxTTLHours, l.maxSensitiveHours)
	}
}
