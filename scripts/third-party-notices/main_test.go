package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func moduleDir(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestWriteGivesEveryLicenseAndNotice(t *testing.T) {
	mods := []module{
		{Path: "example.com/a", Version: "v1.2.3", Dir: moduleDir(t, map[string]string{"LICENSE.txt": "A license", "NOTICE": "A notice\n", "README": "not this"})},
		{Path: "example.com/b", Version: "v0.1.0", Dir: moduleDir(t, map[string]string{"license": "B license\n", "COPYING.LESSER": "B copying\n"})},
	}
	var out strings.Builder
	if err := write(&out, mods, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"example.com/a v1.2.3\nSource: https://pkg.go.dev/example.com/a@v1.2.3\n",
		"---- LICENSE.txt ----\n\nA license\n", "---- NOTICE ----\n\nA notice\n",
		"example.com/b v0.1.0\n", "---- license ----\n\nB license\n", "---- COPYING.LESSER ----\n\nB copying\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "not this") {
		t.Errorf("output has the README:\n%s", out.String())
	}
}

func TestWriteFailsForAModuleWithoutLicense(t *testing.T) {
	mods := []module{
		{Path: "example.com/a", Version: "v1.0.0", Dir: moduleDir(t, map[string]string{"LICENSE": "A license\n"})},
		{Path: "example.com/nolicense", Version: "v1.0.0", Dir: moduleDir(t, map[string]string{"NOTICE": "only a notice\n"})},
	}
	var out strings.Builder
	err := write(&out, mods, nil)
	if err == nil || !strings.Contains(err.Error(), "example.com/nolicense v1.0.0 has no license file") {
		t.Fatalf("write = %v, want the module without a license named", err)
	}
	if out.Len() != 0 {
		t.Errorf("write wrote %d bytes before failing, want none", out.Len())
	}
}

func TestWriteGivesOtherPartsAfterTheModules(t *testing.T) {
	mods := []module{{Path: "example.com/a", Version: "v1.0.0", Dir: moduleDir(t, map[string]string{"LICENSE": "A license\n"})}}
	font := filepath.Join(moduleDir(t, map[string]string{"LICENSE.txt": "Font license"}), "LICENSE.txt")
	var out strings.Builder
	if err := write(&out, mods, []other{{"Some Font (static/fonts), SIL Open Font License 1.1", font}}); err != nil {
		t.Fatal(err)
	}
	want := "\nSome Font (static/fonts), SIL Open Font License 1.1\n\n---- LICENSE.txt ----\n\nFont license\n"
	if !strings.HasSuffix(out.String(), want) {
		t.Errorf("output does not end with %q:\n%s", want, out.String())
	}
}
