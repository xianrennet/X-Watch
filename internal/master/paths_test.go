package master

import (
	"path/filepath"
	"runtime"
	"testing"
)

func TestUIPathRelativeToProgramDir(t *testing.T) {
	prog := ProgramDir()
	cases := []struct {
		in, want string
	}{
		{filepath.Join(prog, "x-watch.yaml"), "x-watch.yaml"},
		{filepath.Join(prog, "data", "ip2region_v4.xdb"), "data/ip2region_v4.xdb"},
		{filepath.Join(prog, "data", "x-watch.db"), "data/x-watch.db"},
		{"data/ip2region_v6.xdb", "data/ip2region_v6.xdb"},
		{"./x-watch.yaml", "x-watch.yaml"},
		{"", ""},
		{"   ", ""},
	}
	for _, c := range cases {
		if got := UIPath(c.in); got != c.want {
			t.Errorf("UIPath(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestUIPathNeverAbsolute(t *testing.T) {
	prog := ProgramDir()
	outside := filepath.Join(filepath.Dir(prog), "shared", "ip2region_v4.xdb")
	abs := []string{
		filepath.Join(prog, "x-watch.yaml"),
		filepath.Join(prog, "data", "ip2region_v4.xdb"),
		outside,
	}
	if runtime.GOOS == "windows" {
		abs = append(abs, `D:\libs\ip2region_v4.xdb`)
	}
	for _, p := range abs {
		got := UIPath(p)
		if got == "" {
			t.Errorf("UIPath(%q) unexpectedly empty", p)
			continue
		}
		if filepath.IsAbs(got) {
			t.Errorf("UIPath(%q) = %q, still an absolute path", p, got)
		}
	}
}

func TestResolveUIPathRoundTrip(t *testing.T) {
	prog := ProgramDir()
	cases := []string{
		filepath.Join(prog, "x-watch.yaml"),
		filepath.Join(prog, "data", "ip2region_v4.xdb"),
		filepath.Join(filepath.Dir(prog), "shared", "ip2region_v6.xdb"),
	}
	if runtime.GOOS == "windows" {
		cases = append(cases, `D:\libs\ip2region_v4.xdb`)
	}
	for _, abs := range cases {
		rel := UIPath(abs)
		got := ResolveUIPath(rel)
		if filepath.Clean(got) != filepath.Clean(abs) {
			t.Errorf("round trip %q -> %q -> %q", abs, rel, got)
		}
	}
}

func TestResolveUIPathAbsoluteBackwardCompatible(t *testing.T) {
	abs := filepath.Join(ProgramDir(), "data", "legacy.xdb")
	if got := ResolveUIPath(abs); filepath.Clean(got) != filepath.Clean(abs) {
		t.Errorf("historical absolute path changed: %q -> %q", abs, got)
	}
	if got := ResolveUIPath(""); got != "" {
		t.Errorf("empty path should stay empty, got %q", got)
	}
}

func TestResolveUIPathBaseIsProgramDir(t *testing.T) {
	want := filepath.Join(ProgramDir(), "data", "ip2region_v4.xdb")
	if got := ResolveUIPath("data/ip2region_v4.xdb"); filepath.Clean(got) != filepath.Clean(want) {
		t.Errorf("relative path resolved to %q, want %q", got, want)
	}
}
