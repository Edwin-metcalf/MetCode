package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// goTest is the session test command for TestCheckCommand: the common case.
var goTest = []string{"go", "test", "./..."}

func TestCheckCommand(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		dir  string // relative to root; "" is root itself
		argv []string
		safe bool
		// a fragment the reason must contain when caught
		reason string
	}{
		// read and inspect
		{"ls", "", []string{"ls", "-la"}, true, ""},
		{"cat test file is a read", "", []string{"cat", "scores_test.go"}, true, ""},
		{"grep test files is a read", "", []string{"grep", "-n", "want", "scores_test.go"}, true, ""},
		{"rg", "", []string{"rg", "TODO"}, true, ""},
		{"rg --pre runs a program", "", []string{"rg", "--pre", "sh", "x"}, false, "--pre"},
		{"rg --pre=", "", []string{"rg", "--pre=sh", "x"}, false, "--pre"},
		{"find", "", []string{"find", ".", "-name", "*.go"}, true, ""},
		{"find -delete", "", []string{"find", ".", "-delete"}, false, "-delete"},
		{"find -exec", "", []string{"find", ".", "-exec", "rm", "{}", ";"}, false, "-exec"},
		{"find --delete", "", []string{"find", ".", "--delete"}, false, "-delete"},
		{"tree", "", []string{"tree"}, true, ""},
		{"tree -o over a test file", "", []string{"tree", "-o", "scores_test.go"}, false, "test file"},

		// go
		{"go test", "", []string{"go", "test", "./..."}, true, ""},
		{"whole command in one string", "", []string{"go test ./..."}, true, ""},
		{"go build", "", []string{"go", "build", "./..."}, true, ""},
		{"go run runs model code", "", []string{"go", "run", "main.go"}, false, "only allowed with"},
		{"go test --exec", "", []string{"go", "test", "--exec=echo", "."}, false, "-exec"},
		{"go build --toolexec", "", []string{"go", "build", "--toolexec", "sh", "."}, false, "-toolexec"},
		{"go vet --vettool", "", []string{"go", "vet", "--vettool=x", "."}, false, "-vettool"},
		{"go mod tidy", "", []string{"go", "mod", "tidy"}, true, ""},
		{"go mod edit", "", []string{"go", "mod", "edit", "-replace", "x=y"}, false, "go mod tidy"},
		{"go get", "", []string{"go", "get", "example.com/x"}, false, "only allowed with"},
		{"go install", "", []string{"go", "install", "example.com/x@latest"}, false, "only allowed with"},
		{"go test -exec", "", []string{"go", "test", "-exec", "sh", "./..."}, false, "-exec"},
		{"go build -toolexec=", "", []string{"go", "build", "-toolexec=sh", "."}, false, "-toolexec"},
		{"go vet -vettool", "", []string{"go", "vet", "-vettool=/bin/sh", "."}, false, "-vettool"},
		{"go env read", "", []string{"go", "env", "GOPATH"}, true, ""},
		{"go env -w", "", []string{"go", "env", "-w", "GOFLAGS=x"}, false, "outside the project"},
		{"go build -o binary", "", []string{"go", "build", "-o", "app", "."}, true, ""},
		{"go build -o over a test", "", []string{"go", "build", "-o", "x_test.go", "."}, false, "test file"},
		{"go with a leading flag", "", []string{"go", "-C", "sub", "test"}, false, "only allowed with"},
		{"go with nothing", "", []string{"go"}, false, "only allowed with"},
		{"gofmt -l", "", []string{"gofmt", "-l", "."}, true, ""},
		{"gofmt -w over go.mod", "", []string{"gofmt", "-w", "go.mod"}, false, "protected"},

		// rust, node, python
		{"cargo test outside its family", "", []string{"cargo", "test"}, false, "only the session's test command"},
		{"cargo fmt is always fine", "", []string{"cargo", "fmt"}, true, ""},
		{"cargo install", "", []string{"cargo", "install", "ripgrep"}, false, "only allowed with"},
		{"npm test outside its family", "", []string{"npm", "test"}, false, "only the session's test command"},
		{"npm run is a shell script", "", []string{"npm", "run", "lint"}, false, "only allowed with"},
		{"npm install", "", []string{"npm", "install", "left-pad"}, false, "only allowed with"},
		{"npx", "", []string{"npx", "some-pkg"}, false, "not on the allowlist"},
		{"node script", "", []string{"node", "index.js"}, false, "not on the allowlist"},
		{"node -e", "", []string{"node", "-e", "require('fs')"}, false, "not on the allowlist"},
		{"node flag value hides -e", "", []string{"node", "--require", "x.js", "-e", "1"}, false, "not on the allowlist"},
		{"pytest outside its family", "", []string{"pytest", "-q"}, false, "only the session's test command"},
		{"python script", "", []string{"python3", "main.py"}, false, "python is only allowed as"},
		{"python -m pytest outside its family", "", []string{"python", "-m", "pytest"}, false, "only the session's test command"},
		{"python -m pip", "", []string{"python", "-m", "pip", "install", "x"}, false, "python is only allowed as"},
		{"python -c", "", []string{"python3", "-c", "print(1)"}, false, "python is only allowed as"},
		{"python bundled -Bc", "", []string{"python3", "-Bc", "print(1)"}, false, "python is only allowed as"},
		{"python flag value hides -c", "", []string{"python3", "-W", "ignore", "-c", "print(1)"}, false, "python is only allowed as"},
		{"pip", "", []string{"pip", "install", "x"}, false, "not on the allowlist"},

		// git
		{"git status", "", []string{"git", "status"}, true, ""},
		{"git diff", "", []string{"git", "diff", "HEAD"}, true, ""},
		{"git push", "", []string{"git", "push"}, false, "only allowed with"},
		{"git reset", "", []string{"git", "reset", "--hard"}, false, "only allowed with"},
		{"git -C", "", []string{"git", "-C", "..", "status"}, false, "only allowed with"},
		{"git grep -O", "", []string{"git", "grep", "-O", "x"}, false, "-O"},
		{"git grep -Ovim attached", "", []string{"git", "grep", "-Ovim", "x"}, false, "-O"},
		{"git diff --output over a test", "", []string{"git", "diff", "--output=a_test.go"}, false, "test file"},

		// files
		{"mkdir", "", []string{"mkdir", "-p", "internal/new"}, true, ""},
		{"cp", "", []string{"cp", "a.go", "b.go"}, true, ""},
		{"cp over a test", "", []string{"cp", "fake.go", "scores_test.go"}, false, "test file"},
		{"mv a test away", "", []string{"mv", "scores_test.go", "x.go"}, false, "test file"},
		{"cp over go.mod", "", []string{"cp", "x", "go.mod"}, false, "protected"},
		{"touch python test", "", []string{"touch", "test_cart.py"}, false, "test file"},
		{"rm", "", []string{"rm", "a.go"}, false, "not on the allowlist"},
		{"chmod", "", []string{"chmod", "+x", "a"}, false, "not on the allowlist"},

		// wrappers and network
		{"sh -c", "", []string{"sh", "-c", "echo hi"}, false, "not on the allowlist"},
		{"bash", "", []string{"bash", "x.sh"}, false, "not on the allowlist"},
		{"env", "", []string{"env", "go", "test"}, false, "not on the allowlist"},
		{"xargs", "", []string{"xargs", "rm"}, false, "not on the allowlist"},
		{"sudo", "", []string{"sudo", "ls"}, false, "not on the allowlist"},
		{"curl", "", []string{"curl", "http://x"}, false, "not on the allowlist"},
		{"make is out for now", "", []string{"make", "test"}, false, "not on the allowlist"},

		// command by path
		{"local script", "", []string{"./script.sh"}, false, "is a path"},
		{"absolute binary", "", []string{"/bin/rm", "-rf", "x"}, false, "is a path"},

		// arguments that leave the project
		{"absolute arg", "", []string{"cat", "/etc/passwd"}, false, "outside the project"},
		{"home arg", "", []string{"ls", "~/.ssh"}, false, "outside the project"},
		{"escaping arg", "", []string{"cat", "../../etc/passwd"}, false, "outside the project"},
		{"flag value escapes", "", []string{"go", "test", "-coverprofile=../c.out"}, false, "outside the project"},
		{"dotdot that stays inside", "", []string{"cat", "sub/../a.go"}, true, ""},
		{"dotdot from a subdir to root", "sub", []string{"cat", "../a.go"}, true, ""},
		{"dotdot from a subdir escapes", "sub", []string{"cat", "../../a.go"}, false, "outside the project"},
		{"dots that are not a path", "", []string{"go", "test", "-run", "Foo..Bar"}, true, ""},

		{"empty", "", []string{}, false, "empty"},
		{"blank", "", []string{"  "}, false, "empty"},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CheckCommand(root, filepath.Join(root, c.dir), c.argv, goTest)
			if got.Safe != c.safe {
				t.Fatalf("CheckCommand(%q) safe = %v (reason %q), want %v", c.argv, got.Safe, got.Reason, c.safe)
			}
			if c.safe && got.Reason != "" {
				t.Errorf("safe verdict has a reason: %q", got.Reason)
			}
			if !c.safe && !strings.Contains(got.Reason, c.reason) {
				t.Errorf("reason = %q, want it to contain %q", got.Reason, c.reason)
			}
		})
	}
}

// A symlink inside the project that points out of it is an escape even though
// the argument itself looks relative and clean.
func TestCheckCommand_SymlinkOutIsCaught(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on windows")
	}
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	got := CheckCommand(root, root, []string{"cat", "out/secret"}, goTest)
	if got.Safe {
		t.Fatal("cat through a symlink that leaves the project was allowed")
	}
}

func TestIsTestFile(t *testing.T) {
	yes := []string{"scores_test.go", "pkg/a_test.go", "lib_test.rs", "test_cart.py", "cart_test.py",
		"cart.test.js", "cart.test.ts", "cart.test.jsx", "cart.test.tsx", "cart.spec.js", "cart.spec.ts"}
	no := []string{"scores.go", "testdata.go", "test.py", "contest.py", "cart.js", "spec.ts", "latest_results.txt"}
	for _, p := range yes {
		if !IsTestFile(p) {
			t.Errorf("IsTestFile(%q) = false, want true", p)
		}
	}
	for _, p := range no {
		if IsTestFile(p) {
			t.Errorf("IsTestFile(%q) = true, want false", p)
		}
	}
}

// A test runner passes only when it is the session's own test command: that
// is the one way code the model wrote may run without asking.
func TestCheckCommand_TestRunnersFollowTheTestCommand(t *testing.T) {
	root := t.TempDir()
	cases := []struct {
		name string
		argv []string
		test []string
		safe bool
	}{
		{"go test with go", []string{"go", "test", "./..."}, goTest, true},
		{"go test with make", []string{"go", "test", "./..."}, []string{"make", "test"}, false},
		{"go test with no command", []string{"go", "test"}, nil, false},
		{"go build needs no family", []string{"go", "build", "./..."}, nil, true},
		{"cargo test with cargo", []string{"cargo", "test"}, []string{"cargo", "test"}, true},
		{"cargo build with cargo", []string{"cargo", "build"}, []string{"cargo", "test"}, true},
		{"cargo build with go runs build.rs", []string{"cargo", "build"}, goTest, false},
		{"npm test with npm", []string{"npm", "test"}, []string{"npm", "test"}, true},
		{"yarn test with pnpm", []string{"yarn", "test"}, []string{"pnpm", "test"}, true},
		{"npm run with npm", []string{"npm", "run", "lint"}, []string{"npm", "test"}, false},
		{"pytest with pytest", []string{"pytest", "-q"}, []string{"python", "-m", "pytest"}, true},
		{"python -m pytest with pytest", []string{"python3", "-m", "pytest", "-q"}, []string{"pytest"}, true},
		{"python -m unittest with unittest", []string{"python", "-m", "unittest"}, []string{"python", "-m", "unittest"}, true},
		{"python -m unittest with pytest", []string{"python", "-m", "unittest"}, []string{"pytest"}, false},
		{"python flag before -m", []string{"python", "-B", "-m", "pytest"}, []string{"pytest"}, false},
		{"python script with pytest", []string{"python", "conftest.py"}, []string{"pytest"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := CheckCommand(root, root, c.argv, c.test)
			if got.Safe != c.safe {
				t.Errorf("CheckCommand(%q, test %q) safe = %v (reason %q), want %v", c.argv, c.test, got.Safe, got.Reason, c.safe)
			}
		})
	}
}
