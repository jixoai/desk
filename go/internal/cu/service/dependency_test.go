package service

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestCUServiceHasNoViewerDependency is the task 2.3 architectural guard: the
// AI-facing CU service must reach the desktop through its own providers, never
// through the WebRTC viewer, the bridge or the engine's NSL1 decode loop. A
// direct import edge is enough to break this invariant, so keep the check
// source-level and cheap.
func TestCUServiceHasNoViewerDependency(t *testing.T) {
	forbidden := []string{
		"github.com/jixoai/desk/go/internal/bridge",
		"github.com/jixoai/desk/go/internal/engine",
		"github.com/jixoai/desk/go/internal/nsli",
		"github.com/pion/webrtc",
	}
	for _, dir := range []string{".", "../remotestate"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			for _, imported := range file.Imports {
				value, err := strconv.Unquote(imported.Path.Value)
				if err != nil {
					t.Fatalf("import path %s: %v", imported.Path.Value, err)
				}
				for _, prefix := range forbidden {
					if value == prefix || strings.HasPrefix(value, prefix+"/") {
						t.Errorf("%s imports viewer stack package %q; the direct AI path must stay independent", path, value)
					}
				}
			}
		}
	}
}
