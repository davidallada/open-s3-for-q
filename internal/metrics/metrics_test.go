package metrics

import (
	"strings"
	"testing"
)

func TestKindOfPath(t *testing.T) {
	tests := []struct{ path, want string }{
		{"/", "service"},
		{"/b", "bucket"},
		{"/b/", "bucket"},
		{"/b/k", "object"},
		{"/b/dir/k", "object"},
		{"/b/dir/", "object"},
	}
	for _, tc := range tests {
		t.Run(strings.ReplaceAll(tc.path, "/", ":"), func(t *testing.T) {
			if got := kind(tc.path); got != tc.want {
				t.Errorf("kind(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}
