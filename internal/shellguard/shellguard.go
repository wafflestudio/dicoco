// Package shellguard interprets the agent's shell scripts without a real shell.
// OpenCode matches permission patterns against command text, which does not see
// redirections, variables or assignments. This package checks what a command
// would actually do: which program runs with which arguments, and which files
// it opens. Scripts see only the workspace and no secrets.
package shellguard

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/interp"
	"mvdan.cc/sh/v3/syntax"
)

// directories are searched for programs. A script cannot change this list.
var directories = []string{"/usr/local/bin", "/usr/bin", "/bin"}

// inherited are the only environment variables scripts and programs receive.
var inherited = []string{
	"HOME", "LANG", "LC_ALL", "TZ", "GH_CONFIG_DIR", "GH_PROMPT_DISABLED", "GH_PAGER", "GH_NO_UPDATE_NOTIFIER",
	"HTTPS_PROXY", "HTTP_PROXY", "NO_PROXY", "https_proxy", "http_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR",
}

type access int

const (
	// noFiles programs never treat an argument as a file to read.
	noFiles access = iota
	// readFiles programs read named files; a directory argument is harmless.
	readFiles
	// walkFiles programs also list or search directories.
	walkFiles
)

var programs = map[string]access{
	"gh": noFiles, // Its own guard rejects file arguments.
	"tr": noFiles, "basename": noFiles, "dirname": noFiles,
	"cat": readFiles, "head": readFiles, "tail": readFiles, "cut": readFiles, "wc": readFiles, "jq": readFiles,
	"paste": readFiles, "column": readFiles, "sort": readFiles, "uniq": readFiles,
	"rg": walkFiles, "grep": walkFiles, "ls": walkFiles, "stat": walkFiles, "du": walkFiles, "git": walkFiles,
}

// forbidden options run other programs, write files, or take file names from
// input, where the path check cannot see them.
var forbidden = map[string][]string{
	"rg":   {"--pre", "--hostname-bin"},
	"sort": {"--files0", "--compress", "--out", "-o", "-T", "--temp"},
	"wc":   {"--files0"},
	"du":   {"--files0"},
	"git":  {"--ext", "--textc", "--ou", "--pathspec-from", "--exec", "-c", "-C", "--git-dir", "--work-tree", "--paginate"},
}

var gitCommands = []string{"status", "diff", "log", "show", "ls-files", "--version"}

type Shell struct {
	// Root is the only directory scripts may read.
	Root           string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Run interprets a script and returns its exit status.
func (s Shell) Run(ctx context.Context, script string) (int, error) {
	root, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		return 1, err
	}
	directory, err := os.Getwd()
	if err != nil {
		return 1, err
	}
	if directory, err = filepath.EvalSymlinks(directory); err != nil {
		return 1, err
	}
	if !within(root, directory) {
		return 1, errors.New("working directory is outside the workspace")
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(script), "")
	if err != nil {
		return 2, err
	}
	environment := []string{"PATH=" + strings.Join(directories, ":")}
	for _, name := range inherited {
		if value, ok := os.LookupEnv(name); ok {
			environment = append(environment, name+"="+value)
		}
	}
	g := guard{root: root, environment: environment}
	runner, err := interp.New(
		interp.Env(expand.ListEnviron(environment...)),
		interp.Dir(directory),
		interp.StdIO(s.Stdin, s.Stdout, s.Stderr),
		interp.OpenHandler(g.open),
		interp.ReadDirHandler2(g.readDir),
		interp.StatHandler(g.stat),
		interp.ExecHandlers(func(interp.ExecHandlerFunc) interp.ExecHandlerFunc { return g.exec }),
	)
	if err != nil {
		return 1, err
	}
	err = runner.Run(ctx, file)
	var status interp.ExitStatus
	if errors.As(err, &status) {
		return int(status), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

type guard struct {
	root        string
	environment []string
}

func within(root, path string) bool {
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/")
}

// allowed reports whether path stays in the workspace after resolving links.
// A path that does not exist is allowed: using it only produces an error.
func (g guard) allowed(directory, path string) bool {
	if !filepath.IsAbs(path) {
		path = filepath.Join(directory, path)
	}
	if path = filepath.Clean(path); path == os.DevNull {
		return true
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return errors.Is(err, fs.ErrNotExist) && !dangling(path)
	}
	return within(g.root, resolved)
}

// dangling reports a link whose target is missing right now.
func dangling(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func denied(path string) error {
	return &fs.PathError{Op: "open", Path: path, Err: errors.New("outside the workspace; denied by dicoco policy")}
}

// open serves redirections. Only the null device may be written.
func (g guard) open(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	if path != os.DevNull && (flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC|os.O_APPEND) != 0 || !g.allowed(interp.HandlerCtx(ctx).Dir, path)) {
		return nil, denied(path)
	}
	return interp.DefaultOpenHandler()(ctx, path, flag, perm)
}

func (g guard) readDir(ctx context.Context, path string) ([]fs.DirEntry, error) {
	if !g.allowed(interp.HandlerCtx(ctx).Dir, path) {
		return nil, denied(path)
	}
	return interp.DefaultReadDirHandler2()(ctx, path)
}

func (g guard) stat(ctx context.Context, path string, follow bool) (fs.FileInfo, error) {
	if !g.allowed(interp.HandlerCtx(ctx).Dir, path) {
		return nil, denied(path)
	}
	return interp.DefaultStatHandler()(ctx, path, follow)
}

// check validates expanded arguments, so quoting and variables cannot hide a path.
func (g guard) check(directory string, args []string) error {
	kind, ok := programs[args[0]]
	if !ok {
		return fmt.Errorf("%s: command not allowed by dicoco policy", args[0])
	}
	if kind == noFiles {
		return nil
	}
	if args[0] == "git" && (len(args) < 2 || !slices.Contains(gitCommands, args[1])) {
		return errors.New("git: only status, diff, log, show and ls-files are allowed by dicoco policy")
	}
	for i, arg := range args[1:] {
		for _, option := range forbidden[args[0]] {
			if strings.HasPrefix(arg, option) {
				return fmt.Errorf("%s: option %s not allowed by dicoco policy", args[0], option)
			}
		}
		if args[0] == "jq" && (strings.Contains(arg, "import") || strings.Contains(arg, "include")) {
			return errors.New("jq: modules not allowed by dicoco policy")
		}
		candidates := []string{arg}
		if strings.HasPrefix(arg, "-") {
			candidates = nil
			if _, value, found := strings.Cut(arg, "="); found {
				candidates = append(candidates, value)
			}
			// Short options may carry a value: -f/path, or -nf/path.
			if !strings.HasPrefix(arg, "--") {
				for j := 2; j < len(arg); j++ {
					candidates = append(candidates, arg[j:])
				}
			}
		}
		for _, path := range candidates {
			if path == "" || g.allowed(directory, path) {
				continue
			}
			if info, err := os.Stat(resolve(directory, path)); kind == readFiles && err == nil && info.IsDir() {
				continue // For example the delimiter in cut -d/.
			}
			return fmt.Errorf("%s: argument %d: %w", args[0], i+1, denied(path))
		}
	}
	return nil
}

func resolve(directory, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(directory, path)
}

func (g guard) exec(ctx context.Context, args []string) error {
	hc := interp.HandlerCtx(ctx)
	directory, err := filepath.EvalSymlinks(hc.Dir)
	if err == nil && !within(g.root, directory) {
		err = denied(hc.Dir)
	}
	if err == nil {
		err = g.check(directory, args)
	}
	if err != nil {
		fmt.Fprintln(hc.Stderr, err)
		return interp.ExitStatus(126)
	}
	program := ""
	for _, candidate := range directories {
		path := filepath.Join(candidate, args[0])
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			program = path
			break
		}
	}
	if program == "" {
		fmt.Fprintf(hc.Stderr, "%s: command not found\n", args[0])
		return interp.ExitStatus(127)
	}
	cmd := exec.CommandContext(ctx, program, args[1:]...)
	cmd.Dir, cmd.Env = directory, slices.Clone(g.environment)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = hc.Stdin, hc.Stdout, hc.Stderr
	cmd.WaitDelay = 2 * time.Second
	err = cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if code := exit.ExitCode(); code > 0 {
			return interp.ExitStatus(code)
		}
		return interp.ExitStatus(141) // Killed by a signal, such as a closed pipe.
	}
	if err != nil {
		fmt.Fprintln(hc.Stderr, err)
		return interp.ExitStatus(126)
	}
	return nil
}
