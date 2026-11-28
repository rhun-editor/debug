// The Debug extension for rhun: it declares Delve, debugpy, js-debug and lldb-dap as debuggers
// (extension.ini) and prepares Go, Python and Node launches before rhun starts the adapter (feature
// debug, debug-resolve).
package main

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"github.com/rhun-editor/extension-protocol/go/rhunext"
)

type debug struct {
	project string
}

func (d *debug) Ready(ext *rhunext.Ext, project string) { d.project = project }

func (d *debug) Run(ext *rhunext.Ext, command string, doc rhunext.Doc) {
	switch command {
	case "debug.install_delve":
		ext.Term("go install github.com/go-delve/delve/cmd/dlv@latest")
	case "debug.install_debugpy":
		ext.Term(d.python("") + " -m pip install debugpy")
	case "debug.install_js_debug":
		ext.Term(jsDebugInstall)
	}
}

func (d *debug) Event(ext *rhunext.Ext, ev rhunext.Event) {}

// ResolveDebug fills in a Go or Python configuration (C needs nothing).
func (d *debug) ResolveDebug(ext *rhunext.Ext, req rhunext.DebugResolveRequest) (rhunext.DebugConfig, error) {
	switch req.Type {
	case "go":
		return d.resolveGo(ext, req)
	case "python":
		return d.resolvePython(req)
	case "node":
		return d.resolveNode(req)
	}
	return nil, nil
}

// jsDebugInstall fetches js-debug's DAP server where extension.ini's node and pwa-node start it
const jsDebugInstall = "mkdir -p ~/.local/share/rhun-js-debug && curl -fsSL https://github.com/microsoft/vscode-js-debug/releases/download/v1.140.1/js-debug-dap-v1.140.1.tar.gz | tar xz -C ~/.local/share/rhun-js-debug"

// resolveNode: js-debug's own type (pwa-node), the open file when there is no program, the project as
// the folder; a TypeScript file runs through the project's tsx (or ts-node) when it has one; the
// sources' maps and skipping Node's internals as VS Code does
func (d *debug) resolveNode(req rhunext.DebugResolveRequest) (rhunext.DebugConfig, error) {
	c := append(rhunext.DebugConfig(nil), req.Config...)
	c.Set("type", rhunext.DebugStr("pwa-node"))
	if req.Request == "launch" && c.String("program") == "" && c.String("runtimeExecutable") == "" {
		if req.Path == "" {
			return nil, errors.New("no program: open a JavaScript or TypeScript file or set program in launch.ini")
		}
		c.Set("program", rhunext.DebugStr(wire(req.Path)))
	}
	if c.String("cwd") == "" && d.project != "" {
		c.Set("cwd", rhunext.DebugStr(d.project))
	}
	program := c.String("program")
	if c.String("runtimeExecutable") == "" && (strings.HasSuffix(program, ".ts") || strings.HasSuffix(program, ".tsx") || strings.HasSuffix(program, ".mts")) {
		for _, runner := range []string{"tsx", "ts-node"} {
			bin := filepath.Join(d.project, "node_modules", ".bin", runner)
			if _, err := os.Stat(bin); err == nil {
				c.Set("runtimeExecutable", rhunext.DebugStr(wire(bin)))
				break
			}
		}
	}
	if _, ok := c.Get("skipFiles"); !ok {
		c.SetList("skipFiles", []string{"<node_internals>/**"})
	}
	if _, ok := c.Get("sourceMaps"); !ok {
		c.Set("sourceMaps", rhunext.DebugBoolean(true))
	}
	return c, nil
}

// resolveGo: the active file's package when there is no program, test mode for a _test.go file,
// "Test at cursor" (testAtCursor = yes) as -test.run ^TestXxx$, and a clear refusal outside a module.
func (d *debug) resolveGo(ext *rhunext.Ext, req rhunext.DebugResolveRequest) (rhunext.DebugConfig, error) {
	c := append(rhunext.DebugConfig(nil), req.Config...)
	program := c.String("program")
	if program == "" {
		switch {
		case req.Path != "":
			program = wire(filepath.Dir(req.Path))
		case d.project != "":
			program = d.project
		default:
			return nil, errors.New("no program: open a Go file or set program in launch.ini")
		}
		c.Set("program", rhunext.DebugStr(program))
	}
	dir := program
	if strings.HasSuffix(program, ".go") {
		dir = filepath.Dir(program)
	}
	if req.Request == "launch" {
		mod := d.moduleDir(dir)
		if mod == "" {
			return nil, errors.New("no Go module (go.mod) in " + wire(dir) + " or above it")
		}
		// Delve builds in its own folder (the project's): a module below the project builds from it
		if c.String("dlvCwd") == "" {
			c.Set("dlvCwd", rhunext.DebugStr(wire(mod)))
		}
		// a package to build: a folder without Go files (${fileDir} with launch.ini open, say) is
		// refused here with what to do, not by Delve's build error
		if m := c.String("mode"); (m == "" || m == "debug" || m == "test") && !strings.HasSuffix(program, ".go") {
			if files, _ := filepath.Glob(filepath.Join(filepath.FromSlash(dir), "*.go")); len(files) == 0 {
				return nil, errors.New("no Go files in " + wire(dir) + ": open a Go file of the package to debug, or set program in launch.ini")
			}
		}
	}
	if c.String("mode") == "" {
		mode := "debug"
		if strings.HasSuffix(req.Path, "_test.go") {
			mode = "test"
		}
		c.Set("mode", rhunext.DebugStr(mode))
	}
	if v, ok := c.Get("testAtCursor"); ok {
		c.Remove("testAtCursor")
		if (v.Kind == rhunext.DebugString && (v.S == "yes" || v.S == "true")) || (v.Kind == rhunext.DebugBool && v.B) {
			if req.Doc == 0 {
				return nil, errors.New("Test at cursor needs a Go test file open")
			}
			text, _, err := ext.TextContext(req.Context, req.Doc)
			if err != nil {
				return nil, err
			}
			name := testAt(string(text), req.At.Line)
			if name == "" {
				return nil, errors.New("the cursor is not in a test function (func TestXxx)")
			}
			c.Set("mode", rhunext.DebugStr("test"))
			c.SetList("args", append(c.List("args"), "-test.run", "^"+name+"$"))
		}
	}
	return c, nil
}

var testFunc = regexp.MustCompile(`^func\s+(Test[A-Za-z0-9_]*)\s*\(`)

// testAt finds the test function the line (1-based) is in: the nearest func TestXxx( at or above it
func testAt(text string, line int) string {
	lines := strings.Split(text, "\n")
	if line > len(lines) {
		line = len(lines)
	}
	for i := line - 1; i >= 0; i-- {
		if m := testFunc.FindStringSubmatch(lines[i]); m != nil {
			return m[1]
		}
		if strings.HasPrefix(lines[i], "func ") {
			return ""
		}
	}
	return ""
}

// moduleDir: the folder of the go.mod in dir or a folder above it ("" without one), up to the
// project's root (both cleaned: rhun's C:/w/app is C:\w\app like the folders filepath.Dir gives
// on Windows)
func (d *debug) moduleDir(dir string) string {
	dir = filepath.Clean(dir)
	project := ""
	if d.project != "" {
		project = filepath.Clean(d.project)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		up := filepath.Dir(dir)
		if up == dir || (project != "" && !strings.HasPrefix(up, project)) {
			return ""
		}
		dir = up
	}
}

// resolvePython: the project's virtual environment when python is not set, and the program in the
// terminal (it reads input there) when console is not set
func (d *debug) resolvePython(req rhunext.DebugResolveRequest) (rhunext.DebugConfig, error) {
	c := append(rhunext.DebugConfig(nil), req.Config...)
	changed := false
	if c.String("python") == "" {
		if p := d.python(""); p != "python3" {
			c.Set("python", rhunext.DebugStr(p))
			changed = true
		}
	}
	if _, ok := c.Get("console"); !ok {
		c.Set("console", rhunext.DebugStr("integratedTerminal"))
		changed = true
	}
	if !changed {
		return nil, nil
	}
	return c, nil
}

// python: the project's .venv or venv interpreter, else python3
func (d *debug) python(fallback string) string {
	if d.project != "" {
		rel := filepath.Join("bin", "python")
		if runtime.GOOS == "windows" {
			rel = filepath.Join("Scripts", "python.exe")
		}
		for _, env := range []string{".venv", "venv"} {
			p := filepath.Join(d.project, env, rel)
			if _, err := os.Stat(p); err == nil {
				return wire(p)
			}
		}
	}
	if fallback != "" {
		return fallback
	}
	return "python3"
}

// wire is a path as rhun writes and expects it: forward slashes on Windows too (C:/w/app). The
// paths the extension puts in a configuration go through it; the paths rhun sends are used as given.
func wire(p string) string {
	return filepath.ToSlash(p)
}

func main() {
	if err := rhunext.RunWith([]string{rhunext.FeatureDebug}, &debug{}); err != nil {
		os.Exit(1)
	}
}
