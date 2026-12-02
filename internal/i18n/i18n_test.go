package i18n

import "testing"

func TestI18nSwitchAndFallback(t *testing.T) {
	if !Set("zh") {
		t.Fatal("failed to switch to zh")
	}
	if got := T("ui.col.host"); got != "主机" {
		t.Fatalf("zh ui.col.host = %q", got)
	}
	if !Set("en") {
		t.Fatal("failed to switch to en")
	}
	if got := T("ui.col.host"); got != "Host" {
		t.Fatalf("en ui.col.host = %q", got)
	}
	if Set("nonexistent") {
		t.Fatal("expected Set(nonexistent) to return false")
	}
	if got := T("missing.key.xyz"); got != "missing.key.xyz" {
		t.Fatalf("expected raw key fallback, got %q", got)
	}
}

func TestNormalizeAndMinimalDetection(t *testing.T) {
	cases := map[string]string{
		"zh_CN.UTF-8": "zh",
		"zh-TW":       "zh",
		"en_US.UTF-8": "en",
		"C":           "en",
		"POSIX":       "en",
		"C.UTF-8":     "en",
		"":            "en",
	}
	for in, want := range cases {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}
