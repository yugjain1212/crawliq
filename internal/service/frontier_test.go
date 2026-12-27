package service

import (
	"reflect"
	"strings"
	"testing"
)

func TestFrontierAdd(t *testing.T) {
	f := newFrontier("https://example.com", 3, func(u string) bool { return !strings.Contains(u, "private") })
	got := f.add([]string{
		"https://example.com", "https://example.com/#top", // same page
		"https://other.com/", "mailto:a@example.com", "https://example.com/private",
		"https://www.example.com/a", "https://example.com/b", "https://example.com/over-limit",
	})
	want := []string{"https://example.com/", "https://www.example.com/a", "https://example.com/b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
