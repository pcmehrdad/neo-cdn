package pathutil_test

import (
	"errors"
	"testing"

	"github.com/pcmehrdad/neo-cdn/internal/pathutil"
)

func TestCanonicalize(t *testing.T) {
	cases := []struct {
		in, want string
		err      bool
	}{
		{"/2024/a.png", "2024/a.png", false},
		{"2024/a.png", "2024/a.png", false},
		{"//2024//a.png", "2024/a.png", false},
		{"2024/a.png/", "2024/a.png", false},
		{"../etc/passwd", "", true},
		{"%2e%2e/x", "", true},
		{"2021/10/dif..jpg", "2021/10/dif..jpg", false}, // double-dot in filename is OK
		{"2022/10/3..png.webp", "2022/10/3..png.webp", false},
		{"", "", true},
	}
	for _, tc := range cases {
		got, err := pathutil.Canonicalize(tc.in)
		if tc.err {
			if err == nil {
				t.Fatalf("%q: expected error", tc.in)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Fatalf("%q: got %q err=%v want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestNormalizeIncomingStrip(t *testing.T) {
	got, err := pathutil.NormalizeIncoming("wp-content/uploads/2024/a.png", []string{"wp-content/uploads/"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "2024/a.png" {
		t.Fatalf("got %q", got)
	}
}

func TestCleanBucket(t *testing.T) {
	if _, err := pathutil.CleanBucket(".neocdn"); !errors.Is(err, pathutil.ErrInvalidKey) && err == nil {
		t.Fatal("expected reject")
	}
	if _, err := pathutil.CleanBucket("mybucket"); err != nil {
		t.Fatal(err)
	}
}
