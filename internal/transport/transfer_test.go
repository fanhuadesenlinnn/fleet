package transport

import "testing"

func TestValidateRemotePath(t *testing.T) {
	valid := []string{"/opt/app", "/etc/nginx/nginx.conf", "/tmp/a.txt"}
	for _, p := range valid {
		if err := ValidateRemotePath(p); err != nil {
			t.Errorf("expected valid %q, got %v", p, err)
		}
	}
	invalid := []string{"", "/", "~", "~/app", "relative/path", "/opt/../etc/passwd"}
	for _, p := range invalid {
		if err := ValidateRemotePath(p); err == nil {
			t.Errorf("expected invalid %q, got nil", p)
		}
	}
}
