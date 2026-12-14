package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The incremental build caches must never travel without the output they
// describe: tsc reads a stale *.tsbuildinfo as "already emitted" and writes
// nothing, which once left a migrated workspace with 0 of 84 services up.
func TestTransferExcludesDropIncrementalCaches(t *testing.T) {
	set := map[string]bool{}
	for _, e := range transferTarExcludes {
		set[e] = true
	}
	for _, want := range []string{"*.tsbuildinfo", ".turbo"} {
		if !set[want] {
			t.Errorf("transferTarExcludes missing %q", want)
		}
	}
	for _, no := range []string{"env", "dist", "build", "target"} {
		if set[no] {
			t.Errorf("%q is an ordinary folder name; excluding it loses files in a migration", no)
		}
	}
}

// Runs the real tar: ordinary folders travel, caches do not.
func TestTransferTarKeepsSourceFolders(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}
	if out, err := exec.Command(bash, "-c", "tar --version").CombinedOutput(); err != nil || !strings.Contains(string(out), "GNU tar") {
		t.Skip("GNU tar not available")
	}
	dir := t.TempDir()
	keep := []string{
		"u/projects/p/scripts/env/resolve.mjs", "u/projects/p/app/transfer/env/route.ts",
		"u/projects/p/web/dist/index.html", "u/projects/p/target/notes.txt",
		"u/domains/d/public_html/wp-includes/js/dist/a.js", "u/domains/d/public_html/wp-content/plugins/x/build/b.js",
	}
	drop := []string{
		"u/projects/p/node_modules/x/i.js", "u/projects/py/env/pyvenv.cfg", "u/projects/py/env/bin/python",
		"u/projects/rs/target/debug/app", "u/projects/p/a.tsbuildinfo",
	}
	write := func(name, body string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range append(append([]string{}, keep...), drop...) {
		write(f, "x")
	}
	write("u/projects/rs/target/CACHEDIR.TAG", "Signature: 8a477f597d28d172789f06886806bc55\n")
	cmd := exec.Command(bash, "-c", "tar"+transferTarExcludeArgs()+" -cf - u | tar -tf -")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got := "\n" + strings.ReplaceAll(string(out), "\r", "")
	for _, f := range keep {
		if !strings.Contains(got, "\n"+f+"\n") {
			t.Errorf("%s was left behind", f)
		}
	}
	for _, f := range drop {
		if strings.Contains(got, "\n"+f+"\n") {
			t.Errorf("%s was copied", f)
		}
	}
}
