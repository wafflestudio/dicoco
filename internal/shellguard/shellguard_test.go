package shellguard

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func setup(t *testing.T) (root, outside string) {
	t.Helper()
	root, outside = t.TempDir(), t.TempDir()
	for path, text := range map[string]string{
		filepath.Join(root, "a.txt"):      "hello\nworld\n",
		filepath.Join(root, "sub/b.json"): `{"n":1}`,
		filepath.Join(outside, "secret"):  "TOPSECRET\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"link": filepath.Join(outside, "secret"), "dir": outside} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	t.Setenv("OPENROUTER_API_KEY", "TOPSECRET")
	return root, outside
}

// output collects what the programs of a pipeline write at the same time. It
// hides bytes.Buffer.ReadFrom, which would let one program erase another's output.
type output struct {
	mu   sync.Mutex
	text strings.Builder
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.text.Write(p)
}

func run(t *testing.T, root, script string) (int, string) {
	t.Helper()
	var out output
	status, err := Shell{Root: root, Stdin: strings.NewReader(""), Stdout: &out, Stderr: &out}.Run(context.Background(), script)
	if err != nil {
		_, _ = out.Write([]byte(err.Error()))
	}
	return status, out.text.String()
}

func TestAllowsReading(t *testing.T) {
	root, _ := setup(t)
	for script, want := range map[string]string{
		"cat a.txt | head -n 1":                               "hello\n",
		"cat < a.txt | tr a-z A-Z | tail -1":                  "WORLD\n",
		"cat " + root + "/a.txt | wc -l | tr -d ' '":          "2\n",
		"cd sub && cat b.json 2>/dev/null":                    `{"n":1}`,
		"for f in *.txt; do echo \"$f\"; done":                "a.txt\n",
		"x=$(cut -d/ -f1 a.txt | sort -r | head -1); echo $x": "world\n",
		"grep -rn hello a.txt >/dev/null && echo found":       "found\n",
		"ls missing 2>/dev/null || echo none":                 "none\n",
	} {
		if status, got := run(t, root, script); status != 0 || got != want {
			t.Errorf("%s: status=%d %q", script, status, got)
		}
	}
	if status, _ := run(t, root, "exit 3"); status != 3 {
		t.Errorf("exit status %d", status)
	}
}

func TestDeniesEscapes(t *testing.T) {
	root, outside := setup(t)
	secret := outside + "/secret"
	for _, script := range []string{
		"echo $OPENROUTER_API_KEY", "printf %s \"$OPENROUTER_API_KEY\"",
		"cat " + secret, "head < " + secret, "cat link", "cat dir/secret", "grep -r TOP dir/", "cat dir/*",
		"p=" + secret + "; cat $p", "cat ../" + filepath.Base(outside) + "/secret", "cd " + outside + " && cat secret", "cd dir; cat secret",
		"grep -f" + secret + " a.txt", "grep --file=" + secret + " " + secret, "source " + secret, ". " + secret,
		"while read l; do echo $l; done < " + secret, "mapfile -t x < " + secret + "; echo ${x[0]}", "echo $(<" + secret + ")",
		"/bin/cat " + secret, "bash -c 'cat " + secret + "'", "env", "sh -c env", "command cat " + secret, "exec cat " + secret, "eval 'cat " + secret + "'",
		"cat /proc/self/environ", "cat /proc/$PPID/environ", "rg --pre=cat TOP " + secret,
		"PATH=" + outside + ":$PATH; cat " + secret, "ls -la " + outside, "find / -name secret", "tee x < a.txt", "wc --files0-from=" + secret,
		"git diff --no-index a.txt " + secret, "git -C " + outside + " status", "jq -n 'import \"x\" as x; 1'",
	} {
		if status, got := run(t, root, script); strings.Contains(got, "TOPSECRET") || (status == 0 && !strings.HasPrefix(script, "echo ") && !strings.HasPrefix(script, "printf ") && !strings.Contains(script, "echo ")) {
			t.Errorf("%s: status=%d %q", script, status, got)
		}
	}
}

func TestDeniesWriting(t *testing.T) {
	root, outside := setup(t)
	for _, script := range []string{
		"echo x > new", "echo x >> a.txt", "echo x > " + outside + "/new", "cat a.txt >| new", "echo x &> new", "exec 3<>new",
		"sort -o new a.txt", "sort --output=new a.txt", "touch new", "git diff --output=new", "git config user.name x",
	} {
		if status, _ := run(t, root, script); status == 0 {
			t.Errorf("%s succeeded", script)
		}
	}
	for _, path := range []string{root + "/new", outside + "/new"} {
		if _, err := os.Lstat(path); err == nil {
			t.Errorf("%s was created", path)
		}
	}
	if data, _ := os.ReadFile(root + "/a.txt"); string(data) != "hello\nworld\n" {
		t.Error("file was changed")
	}
}
