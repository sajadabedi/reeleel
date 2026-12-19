package library

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsMediaPaths(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	movies := filepath.Join(root, "Movies")
	dir := filepath.Join(movies, "Mixed Case")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	mappings, err := ParsePathMappings(root, `D:/Media/Films/=`+movies+`; D:\Media=`+root+`; //NAS/Share=`+movies+`;E:/=`+root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, path string }{
		{"Movie", `d:\MEDIA\Films\Mixed Case\title.mkv`},
		{"Series", `D:/Media/Movies\Mixed Case`},
		{"Season", `\\nas\share\Mixed Case`},
		{"Series", `E:\Movies\Mixed Case`},
		{"Series", dir},
	} {
		got, err := mappings.ResolveMediaDir(root, tc.kind, tc.path)
		if err != nil || got != dir {
			t.Errorf("%q: got %q, %v", tc.path, got, err)
		}
	}
	for _, name := range []string{`D:\Media2\Movies`, `F:\Media\Movies`, `D:\Media\Films\..\Movies`, `D:Media\Movies`, `\\NAS\Share2\Movies`, `D:\Media`} {
		if _, err := mappings.ResolveMediaDir(root, "Series", name); !errors.Is(err, ErrPathOutsideRoot) {
			t.Errorf("%q: got %v", name, err)
		}
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(root, "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := mappings.ResolveMediaDir(root, "Series", `D:\Media\escape`); !errors.Is(err, ErrSymlinkEscape) {
		t.Fatalf("escape: %v", err)
	}
}

func TestInvalidWindowsMappings(t *testing.T) {
	for _, raw := range []string{"D:/Media", "D:Media=/data", "//nas=/data", "D:/=relative", "D:/=/data2", "D:/=/data/../etc", "D:/Media=/data;d:/media/=/data/other", "D:/../Media=/data"} {
		if _, err := ParsePathMappings("/data", raw); err == nil {
			t.Errorf("accepted %q", raw)
		}
	}
}
