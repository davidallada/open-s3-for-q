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
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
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

func TestWriteGivesTheLicensesInFoldersOfLinkedPackages(t *testing.T) {
	dir := moduleDir(t, map[string]string{
		"LICENSE": "Module license\n", "copied/LICENSE": "Copied license\n", "copied/PATENTS": "Copied patents\n",
		"copied/deep/code.go": "", "unused/LICENSE": "Unused license\n",
	})
	var out strings.Builder
	mods := []module{{Path: "example.com/a", Version: "v1.0.0", Dir: dir, packages: []string{dir, filepath.Join(dir, "copied", "deep")}}}
	if err := write(&out, mods, nil); err != nil {
		t.Fatal(err)
	}
	want := "\n---- LICENSE ----\n\nModule license\n" +
		"\n---- copied/LICENSE ----\n\nCopied license\n\n---- copied/PATENTS ----\n\nCopied patents\n"
	if !strings.HasSuffix(out.String(), want) {
		t.Errorf("output does not end with %q:\n%s", want, out.String())
	}
}

// fasthttp's reuseport package has another copyright holder than fasthttp.
func TestTheServersNoticesHoldALicenseBelowAModulesRoot(t *testing.T) {
	mods, err := buildList("../../cmd/open-s3-for-q")
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := write(&out, mods, nil); err != nil {
		t.Fatal(err)
	}
	if want := "\n---- reuseport/LICENSE ----\n"; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q", want)
	}
}

func TestWriteFailsForAModuleWithoutLicense(t *testing.T) {
	mods := []module{
		{Path: "example.com/a", Version: "v1.0.0", Dir: moduleDir(t, map[string]string{"LICENSE": "A license\n"})},
		{Path: "example.com/nolicense", Version: "v1.0.0", Dir: moduleDir(t, map[string]string{"NOTICE": "only a notice\n"})},
	}
	var out strings.Builder
	err := write(&out, mods, nil)
	if err == nil || !strings.Contains(err.Error(), "example.com/nolicense v1.0.0: no license file") {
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
