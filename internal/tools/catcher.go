package tools

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Verdict is what CheckCommand decided. Reason is empty when Safe; otherwise it
// is one short sentence, shown to the user when a caught command asks first and
// sent to the model after "error: command blocked: " when it is refused.
type Verdict struct {
	Safe   bool
	Reason string
}

// cmdRule says what one allowlisted binary may do.
type cmdRule struct {
	// subcommands, when set, must contain args[0]. A leading flag (git -C dir
	// status) is caught rather than parsed: global flags can move the command
	// out of the root or change what it runs.
	subcommands []string
	// deny lists flags that make the command run another program or reach
	// outside the project. Matches the flag itself and its --flag=value form.
	deny []string
	// writes marks a command that can change the files it names, so every
	// argument is checked against the protected files and the test files.
	writes bool
	// writeFlags turn an otherwise read-only command into a write (go build -o).
	writeFlags []string
	// check is for rules a flag list cannot say: go mod only as tidy, or a
	// test runner that may only run when it is the session's test command.
	check func(args, testCommand []string) string
}

// commandRules is the allowlist. Anything not here is caught. It is not a
// sandbox, but it keeps one promise: the only code the model may have written
// that runs without asking is the session's own test command. So go run,
// npm run, node and python <file> are not here, and a test runner (go test,
// cargo, npm test, pytest) only passes when it is the test command's family.
var commandRules = map[string]cmdRule{
	// read and inspect
	"ls": {}, "cat": {}, "head": {}, "tail": {}, "wc": {}, "grep": {},
	"diff": {}, "file": {}, "stat": {}, "pwd": {}, "echo": {}, "which": {},
	"rg":   {deny: []string{"--pre"}},
	"tree": {writeFlags: []string{"-o"}},
	"find": {deny: []string{"-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls"}},

	// go: -exec, -toolexec and -vettool run an arbitrary program. go run is
	// out: it runs whatever the model wrote.
	"go": {
		subcommands: []string{"test", "build", "vet", "fmt", "list", "version", "env", "mod"},
		deny:        []string{"-exec", "-toolexec", "-vettool"},
		writeFlags:  []string{"-o"},
		check:       checkGo,
	},
	"gofmt": {writes: true},

	// cargo build, check and clippy run build.rs, which the model can edit,
	// so only fmt is safe outside a cargo test command
	"cargo": {subcommands: []string{"test", "build", "check", "fmt", "clippy"}, check: checkCargo},

	// npm/yarn/pnpm run is out: a package.json script is a shell command
	"npm":  {subcommands: []string{"test"}, check: checkNodeRunner},
	"yarn": {subcommands: []string{"test"}, check: checkNodeRunner},
	"pnpm": {subcommands: []string{"test"}, check: checkNodeRunner},

	"pytest":  {check: checkPytest},
	"python":  {check: checkPython},
	"python3": {check: checkPython},

	// git: read-only subcommands. --output writes a file, -O runs a pager.
	"git": {
		subcommands: []string{"status", "diff", "log", "show", "blame", "ls-files", "grep"},
		deny:        []string{"--open-files-in-pager", "--ext-diff"},
		writeFlags:  []string{"--output"},
		check:       checkGit,
	},

	// files: write inside the project, but never over the judge
	"mkdir": {writes: true}, "touch": {writes: true},
	"cp": {writes: true}, "mv": {writes: true},
}

// CheckCommand decides whether argv may run without asking. root is the
// project root and dir the directory the command runs in (already inside root).
// testCommand is the session's test command; the files that configure it are
// treated like test files (see IsTestSetupFile). nil means none.
//
// argv[0] is split on spaces first: models often put the whole command in the
// command field ("go test ./..."), and it should be judged as a person reads it.
func CheckCommand(root, dir string, argv, testCommand []string) Verdict {
	if len(argv) == 0 {
		return caught("the command is empty")
	}
	parts := append(strings.Fields(argv[0]), argv[1:]...)
	if len(parts) == 0 {
		return caught("the command is empty")
	}
	name, args := parts[0], parts[1:]

	if strings.ContainsAny(name, `/\`) {
		return caught(fmt.Sprintf("%s is a path, only allowlisted commands run by name", name))
	}
	rule, ok := commandRules[name]
	if !ok {
		return caught(fmt.Sprintf("%s is not on the allowlist", name))
	}

	if rule.subcommands != nil {
		if len(args) == 0 || !slices.Contains(rule.subcommands, args[0]) {
			return caught(fmt.Sprintf("%s is only allowed with: %s", name, strings.Join(rule.subcommands, ", ")))
		}
	}
	for _, arg := range args {
		for _, f := range rule.deny {
			if flagIs(arg, f) {
				return caught(fmt.Sprintf("%s %s can run another program or reach outside the project", name, f))
			}
		}
	}
	if rule.check != nil {
		if reason := rule.check(args, testCommand); reason != "" {
			return caught(reason)
		}
	}

	for _, arg := range args {
		if reason := checkPathArg(root, dir, arg); reason != "" {
			return caught(reason)
		}
	}

	writes := rule.writes
	for _, arg := range args {
		for _, f := range rule.writeFlags {
			if flagIs(arg, f) {
				writes = true
			}
		}
	}
	if writes {
		for _, arg := range args {
			if reason := checkWriteTarget(root, dir, arg, testCommand); reason != "" {
				return caught(fmt.Sprintf("%s would change %s", name, reason))
			}
		}
	}
	return Verdict{Safe: true}
}

func caught(reason string) Verdict { return Verdict{Reason: reason} }

// flagIs reports whether arg is flag f, alone or as f=value, with one dash or
// two: the go command takes -exec and --exec alike. Matching a spelling a tool
// does not accept can only catch too much, never let a command through.
func flagIs(arg, f string) bool {
	name := "-" + strings.TrimLeft(f, "-")
	for _, form := range []string{name, "-" + name} {
		if arg == form || strings.HasPrefix(arg, form+"=") {
			return true
		}
	}
	return false
}

// testFamily names the kind of test command the session runs: pytest or
// unittest when either appears in it (python -m pytest, uv run pytest), else
// the binary (go, cargo, npm, make). Empty when there is none.
func testFamily(testCommand []string) string {
	switch {
	case len(testCommand) == 0:
		return ""
	case slices.Contains(testCommand, "pytest"):
		return "pytest"
	case slices.Contains(testCommand, "unittest"):
		return "unittest"
	}
	return filepath.Base(testCommand[0])
}

// notTheTestCommand is the reason for a test runner outside its family.
func notTheTestCommand(what string) string {
	return what + " runs project code, and only the session's test command may do that"
}

// pathPart is the part of an argument that may be a path: the whole thing, or
// the value of a --flag=value. A bare flag has none.
func pathPart(arg string) string {
	if strings.HasPrefix(arg, "-") {
		if _, v, ok := strings.Cut(arg, "="); ok {
			return v
		}
		return ""
	}
	return arg
}

// checkPathArg catches an argument that points outside the project: absolute,
// home-relative, or escaping the root once resolved from dir (x/../y is fine,
// ../../etc is not). There is no shell, so ~ is never expanded by MetCode, but
// some programs expand it themselves.
func checkPathArg(root, dir, arg string) string {
	p := pathPart(arg)
	if p == "" {
		return ""
	}
	if isRootedPath(p) || strings.HasPrefix(p, "~") {
		return fmt.Sprintf("argument %q is outside the project", arg)
	}
	rel, err := filepath.Rel(root, filepath.Join(dir, p))
	if err != nil {
		return fmt.Sprintf("argument %q is outside the project", arg)
	}
	if _, err := resolveSafePath(root, rel); err != nil {
		return fmt.Sprintf("argument %q is outside the project", arg)
	}
	return ""
}

// checkWriteTarget catches a write to a file edit_file would refuse: protected
// files, anything inside .git, and the test files and test setup that verify
// trusts. Called after checkPathArg, so p is known to stay inside root.
func checkWriteTarget(root, dir, arg string, testCommand []string) string {
	p := pathPart(arg)
	if p == "" {
		return ""
	}
	if isProtected(p) {
		return fmt.Sprintf("%s, a protected file", filepath.Base(p))
	}
	if rel, err := filepath.Rel(root, filepath.Join(dir, p)); err != nil || inGitDirRel(root, rel) {
		return fmt.Sprintf("%s, inside .git", p)
	}
	if IsTestFile(p) {
		return fmt.Sprintf("%s, a test file", filepath.Base(p))
	}
	if IsTestSetupFile(p, testCommand) {
		return fmt.Sprintf("%s, which defines how the tests run", filepath.Base(p))
	}
	return ""
}

// inGitDirRel runs the edit_file .git check on a root-relative path, resolving
// it first so a symlink to .git is seen. A path that cannot be resolved counts
// as inside: the caller is about to refuse a write, so unsure means no.
func inGitDirRel(root, rel string) bool {
	resolved, err := resolveSafePath(root, rel)
	if err != nil {
		return true
	}
	return inGitDir(root, rel, resolved)
}

// IsTestFile reports whether path names a test file by the common conventions.
// Rust unit tests live inside source files and cannot be recognized by name.
func IsTestFile(path string) bool {
	base := filepath.Base(path)
	switch {
	case strings.HasSuffix(base, "_test.go"),
		strings.HasSuffix(base, "_test.rs"),
		strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py"),
		strings.HasSuffix(base, "_test.py"):
		return true
	}
	for _, ext := range []string{".js", ".ts", ".jsx", ".tsx"} {
		if strings.HasSuffix(base, ".test"+ext) {
			return true
		}
	}
	return strings.HasSuffix(base, ".spec.js") || strings.HasSuffix(base, ".spec.ts")
}

// pytestSetup are the files that change what pytest collects or how it judges:
// addopts = -k nothing in any of the config files skips every test.
var pytestSetup = []string{"conftest.py", "pytest.ini", "pyproject.toml", "setup.cfg", "tox.ini"}

// IsTestSetupFile reports whether path configures testCommand, so editing it
// could make a failing suite pass without fixing anything: the Makefile for
// make, package.json for npm/yarn/pnpm, the pytest config and conftest.py for
// pytest. go and cargo add nothing (go.mod is already protected). Matched by
// base name like isProtected, so a nested tests/conftest.py counts too.
func IsTestSetupFile(path string, testCommand []string) bool {
	if len(testCommand) == 0 {
		return false
	}
	base := filepath.Base(path)
	switch filepath.Base(testCommand[0]) {
	case "make":
		return base == "Makefile"
	case "npm", "yarn", "pnpm":
		return base == "package.json"
	}
	// pytest as the command or anywhere in it: python -m pytest, uv run pytest
	if slices.Contains(testCommand, "pytest") || filepath.Base(testCommand[0]) == "pytest" {
		return slices.Contains(pytestSetup, base)
	}
	return false
}

// checkGo: go test only as the test command's family, go mod only for tidy,
// and go env only to read (-w/-u write the user's go config outside the
// project).
func checkGo(args, testCommand []string) string {
	switch args[0] {
	case "test":
		if testFamily(testCommand) != "go" {
			return notTheTestCommand("go test")
		}
	case "mod":
		if len(args) < 2 || args[1] != "tidy" {
			return "go mod is only allowed as go mod tidy"
		}
	case "env":
		for _, a := range args[1:] {
			if a == "-w" || a == "-u" {
				return "go env " + a + " changes settings outside the project"
			}
		}
	}
	return ""
}

// checkGit catches git grep -O, which runs a pager command, in every spelling:
// -O alone, -Ovim attached, or bundled after other short flags (-nO).
func checkGit(args, _ []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "--") && strings.HasPrefix(a, "-") && strings.Contains(a, "O") {
			return "git -O runs another program"
		}
	}
	return ""
}

// checkPython allows exactly python -m pytest and python -m unittest, as the
// test command's family. -m must come first: any other interpreter flag is
// caught rather than parsed, because a flag's value (-W ignore) can hide the
// -c after it. A script file is out too: it runs whatever the model wrote.
func checkPython(args, testCommand []string) string {
	if len(args) < 2 || args[0] != "-m" || (args[1] != "pytest" && args[1] != "unittest") {
		return "python is only allowed as python -m pytest or python -m unittest"
	}
	if testFamily(testCommand) != args[1] {
		return notTheTestCommand("python -m " + args[1])
	}
	return ""
}

func checkPytest(_, testCommand []string) string {
	if testFamily(testCommand) != "pytest" {
		return notTheTestCommand("pytest")
	}
	return ""
}

// checkCargo: everything but cargo fmt can run build.rs or the tests.
func checkCargo(args, testCommand []string) string {
	if args[0] != "fmt" && testFamily(testCommand) != "cargo" {
		return notTheTestCommand("cargo " + args[0])
	}
	return ""
}

// checkNodeRunner: npm/yarn/pnpm test runs a package.json script, which is a
// shell command. It is only safe as the test command, and then package.json
// is locked as its setup file, so the model cannot rewrite the script first.
func checkNodeRunner(args, testCommand []string) string {
	switch testFamily(testCommand) {
	case "npm", "yarn", "pnpm":
		return ""
	}
	return notTheTestCommand("a package.json test script")
}
