package app

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestThirdPartyNotices checks that THIRD_PARTY_NOTICES.txt holds the licence of
// every module linked into Wastegate on every platform it is built for, as it
// stands in the module cache. With WASTEGATE_UPDATE_NOTICES=1 it rewrites the file.
func TestThirdPartyNotices(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("needs the go command")
	}
	type mod struct{ path, version, dir string }
	seen := map[string]mod{}
	for _, goos := range []string{"windows", "linux", "darwin"} {
		cmd := exec.Command("go", "list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}}|{{.Version}}|{{.Dir}}{{end}}{{end}}", "github.com/DaanvS151/wastegate")
		cmd.Env = append(os.Environ(), "GOOS="+goos, "GOARCH=amd64", "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list for %s: %v", goos, err)
		}
		for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if p := strings.Split(strings.TrimSpace(l), "|"); len(p) == 3 {
				seen[p[0]] = mod{p[0], p[1], p[2]}
			}
		}
	}
	paths := make([]string, 0, len(seen))
	for p := range seen {
		paths = append(paths, p)
	}
	sort.Strings(paths)

	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("Wastegate includes the third-party software below. Each part is used under its\nown licence, reproduced in full.\n")
	add := func(title, file string) {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("%s: %v", title, err)
		}
		s := strings.TrimSpace(strings.ReplaceAll(string(text), "\r\n", "\n"))
		fmt.Fprintf(&b, "\n%s\n%s (%s)\n\n%s\n", strings.Repeat("=", 78), title, licenseKind(s), s)
	}
	add("Go standard library and runtime", filepath.Join(strings.TrimSpace(string(goroot)), "LICENSE"))
	for _, p := range paths {
		m := seen[p]
		file := ""
		for _, n := range []string{"LICENSE", "LICENSE.txt", "LICENSE.md", "LICENCE", "COPYING"} {
			if _, err := os.Stat(filepath.Join(m.dir, n)); err == nil {
				file = filepath.Join(m.dir, n)
				break
			}
		}
		if file == "" {
			t.Fatalf("%s %s has no licence file in %s", m.path, m.version, m.dir)
		}
		add(m.path+" "+m.version, file)
	}
	want := b.String()

	if os.Getenv("WASTEGATE_UPDATE_NOTICES") == "1" {
		if err := os.WriteFile(filepath.Join("..", "..", "THIRD_PARTY_NOTICES.txt"), []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got := strings.ReplaceAll(thirdPartyNotices, "\r\n", "\n")
	for _, p := range paths {
		if !strings.Contains(got, "\n"+p+" "+seen[p].version+" (") {
			t.Errorf("THIRD_PARTY_NOTICES.txt lacks %s %s: run WASTEGATE_UPDATE_NOTICES=1 go test -run TestThirdPartyNotices ./internal/app", p, seen[p].version)
		}
	}
	if !t.Failed() && got != want {
		t.Error("THIRD_PARTY_NOTICES.txt is out of date: run WASTEGATE_UPDATE_NOTICES=1 go test -run TestThirdPartyNotices ./internal/app")
	}
	if !strings.Contains(licenseText, "MIT License") || !strings.Contains(licenseText, appAuthor) {
		t.Error("LICENSE should be the MIT licence naming " + appAuthor)
	}
}

// licenseKind names a licence from its text, for the notice headings.
func licenseKind(s string) string {
	switch {
	case strings.Contains(s, "Apache License") && strings.Contains(s, "Version 2.0"):
		return "Apache-2.0"
	case strings.Contains(s, "MIT License") || strings.Contains(s, "Permission is hereby granted, free of charge"):
		return "MIT"
	case strings.Contains(s, "Neither the name of"):
		return "BSD-3-Clause"
	case strings.Contains(s, "Redistribution and use in source and binary forms"):
		return "BSD-2-Clause"
	}
	return "see text"
}
