package main

import (
	"bytes"
	"runtime/debug"
	"testing"
)

func TestVersionDevel(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"version"}, &out, &out); code != 0 {
		t.Fatalf("exit %d: %s", code, out.String())
	}
	if got := out.String(); got != "(devel)\n" {
		t.Fatalf("got %q, want %q", got, "(devel)\n")
	}
}

func TestVersionFrom(t *testing.T) {
	main := &debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: "v0.1.0"}}
	if got := versionFrom(main); got != "v0.1.0" {
		t.Errorf("main shape: got %q", got)
	}
	dep := &debug.BuildInfo{
		Main: debug.Module{Path: "example.test/config", Version: "(devel)"},
		Deps: []*debug.Module{{Path: "example.test/other", Version: "v9"}, {Path: modulePath, Version: "v0.2.0"}},
	}
	if got := versionFrom(dep); got != "v0.2.0" {
		t.Errorf("dep shape: got %q", got)
	}
	if got := versionFrom(&debug.BuildInfo{}); got != "(unknown)" {
		t.Errorf("none: got %q", got)
	}
}
