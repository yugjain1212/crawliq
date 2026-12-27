package audit

import "testing"

func TestAuditor(t *testing.T) {
	a := New()
	a.Add("https://x.com/", 200, `<head><title>Home</title></head><a href="/gone">g</a><img src="a.png">`)
	a.Add("https://x.com/b", 200, `<head><title>Home</title></head><h1>B</h1>`)
	a.Add("https://x.com/gone", 404, "")

	got := map[string]int{}
	for _, i := range a.Issues() {
		got[i.Code]++
	}
	for code, want := range map[string]int{
		"duplicate_title": 2, "broken_link": 1, "http_error": 1,
		"images_missing_alt": 1, "missing_h1": 1, "missing_meta_description": 2,
	} {
		if got[code] != want {
			t.Errorf("%s: got %d, want %d", code, got[code], want)
		}
	}
}
