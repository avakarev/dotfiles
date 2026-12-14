package main

import (
	"slices"
	"testing"
)

func TestEntries(t *testing.T) {
	tests := []struct {
		path string
		want []string
	}{
		{"", []string{}},
		{"/usr/bin", []string{"/usr/bin"}},
		{"/usr/bin:/bin", []string{"/usr/bin", "/bin"}},
		{"/usr/bin::/bin", []string{"/usr/bin", emptyEntry, "/bin"}},
		{"/usr/bin:", []string{"/usr/bin", emptyEntry}},
	}
	for _, tt := range tests {
		if got := entries(tt.path); !slices.Equal(got, tt.want) {
			t.Errorf("entries(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}
